package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ErrVisitNotFound means the planning row is missing or not owned by the patient.
var ErrVisitNotFound = errors.New("visit not found")

// ErrVisitSchema means the column catalog could not be read. The visit stays an error.
var ErrVisitSchema = errors.New("visit schema")

// VisitResult is a patient-safe summary of an EMR visit linked to a PLANNING row.
type VisitResult struct {
	PlanningID    int64
	StartsAt      string
	BranchID      int
	BranchCode    string
	DoctorName    string
	ExamName      string
	Arrived       bool
	HasProtocol   bool
	ProtocolLabel string // human-readable EMR status; empty when unknown
	SummaryText   string // joined non-empty sections; empty → UI placeholder
	Sections      []VisitSection
}

// VisitSection is one non-empty block of a visit protocol (complaints, exam, orders, …).
type VisitSection struct {
	Key   string
	Title string
	Text  string
}

type visitProtocolTexts struct {
	Complaints       string
	History          string
	Exam             string
	Diagnosis        string
	Therapy          string
	Regimen          string
	Recommendations  string
	FollowUp         string
	Referral         string
	GeneralAnamnesis string
	Epidemic         string
	Procedures       string
}

// VisitResultByPlanningID loads PLANNING (owner-checked) and optional MOTCONSU/DATA22/DATA24 texts (read-only).
// A live MOTCONSU with this PLANNING_ID wins. When that id is empty, one chart in the half-open
// window [booking-10min, booking+10min) may be used, and only when that chart matches this booking
// alone for the same doctor. Any tie stays without a protocol.
func (r *MeRepo) VisitResultByPlanningID(ctx context.Context, patientID, planningID int64) (VisitResult, error) {
	if patientID <= 0 || planningID <= 0 {
		return VisitResult{}, ErrVisitNotFound
	}
	var out VisitResult
	var arrived bitInt
	var nom, prenom, patronyme, exam sql.NullString
	err := r.db.QueryRowContext(ctx, `
SELECT
  p.PLANNING_ID,
  CONVERT(varchar(19), p.DATE_START, 120),
  ISNULL(o.FM_ORG_ID, 0),
  ISNULL(o.CODE, ''),
  ISNULL(m.NOM,''), ISNULL(m.PRENOM,''), ISNULL(m.PATRONYME,''),
  ISNULL(ex.NAME, ''),
  CAST(ISNULL(p.PATIENT_ARRIVEE, 0) AS int)
FROM PLANNING p
LEFT JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
LEFT JOIN FM_ORG o ON o.FM_ORG_ID = ps.FM_INTORG_ID
LEFT JOIN MEDECINS m ON m.MEDECINS_ID = ps.MEDECINS_ID
LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
WHERE p.PLANNING_ID = @id
  AND p.PATIENTS_ID = @pid
  AND ISNULL(p.STATUS, 0) = 0`,
		sql.Named("id", planningID),
		sql.Named("pid", patientID),
	).Scan(
		&out.PlanningID, &out.StartsAt, &out.BranchID, &out.BranchCode,
		&nom, &prenom, &patronyme, &exam, &arrived,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return VisitResult{}, ErrVisitNotFound
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("visit planning: %w", err)
	}
	out.DoctorName = DoctorDisplayName(nom.String, prenom.String, patronyme.String)
	out.ExamName = strings.TrimSpace(exam.String)
	out.Arrived = arrived != 0

	// TOP 2 detects an ambiguous visit: more than one live MOTCONSU row must not pick a protocol.
	const motSelect = `
SELECT TOP 2
  m.MOTCONSU_ID,
  ISNULL(m.REC_STATUS,''),
  ISNULL(m.CONS_STATUS,''),
  CAST(m.MOTIF_DE_CONSULTATION AS nvarchar(max)),
  CAST(m.ISTORIQ_ZABOLEVANIQ AS nvarchar(max)),
  CAST(m.OBHIJ_OSMOTR AS nvarchar(max)),
  CAST(m.NAPRAV_KOMMENT AS nvarchar(max))
FROM MOTCONSU m
WHERE m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') <> 'D'`
	type motHit struct {
		id       sql.NullInt64
		rec      sql.NullString
		cons     sql.NullString
		motif    sql.NullString
		history  sql.NullString
		examText sql.NullString
		napKom   sql.NullString
	}
	loadHits := func(query string, args ...any) ([]motHit, error) {
		rows, qerr := r.db.QueryContext(ctx, query, args...)
		if qerr != nil {
			return nil, qerr
		}
		defer rows.Close()
		var got []motHit
		for rows.Next() {
			var h motHit
			if qerr = rows.Scan(&h.id, &h.rec, &h.cons, &h.motif, &h.history, &h.examText, &h.napKom); qerr != nil {
				return nil, qerr
			}
			got = append(got, h)
		}
		return got, rows.Err()
	}
	hits, err := loadHits(motSelect+`
  AND m.PLANNING_ID = @id`,
		sql.Named("pid", patientID),
		sql.Named("id", planningID),
	)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
	}
	usedFallback := false
	if len(hits) == 0 && strings.TrimSpace(out.StartsAt) != "" {
		// PLANNING_ID is often NULL or 0. Match the booking clock and the HEURE wall clock.
		// Each window is [anchor-10min, anchor+10min): the far edge is excluded. Same doctor only.
		hits, err = loadHits(motSelect+`
  AND (m.PLANNING_ID IS NULL OR m.PLANNING_ID = 0)
  AND m.MEDECINS_ID = (
    SELECT ps.MEDECINS_ID
    FROM PLANNING p
    INNER JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
    WHERE p.PLANNING_ID = @id AND p.PATIENTS_ID = @pid
  )
  AND (
    (
      TRY_CONVERT(datetime, CASE WHEN LEN(@start) = 16 THEN @start + ':00' ELSE @start END, 120) IS NOT NULL
      AND m.DATE_CONSULTATION >= DATEADD(minute, -10, TRY_CONVERT(datetime, CASE WHEN LEN(@start) = 16 THEN @start + ':00' ELSE @start END, 120))
      AND m.DATE_CONSULTATION < DATEADD(minute, 10, TRY_CONVERT(datetime, CASE WHEN LEN(@start) = 16 THEN @start + ':00' ELSE @start END, 120))
    )
    OR EXISTS (
      SELECT 1
      FROM PLANNING p
      WHERE p.PLANNING_ID = @id
        AND p.PATIENTS_ID = @pid
        AND p.HEURE IS NOT NULL
        AND p.HEURE <> 0
        AND p.DATE_CONS IS NOT NULL
        AND m.DATE_CONSULTATION >= DATEADD(minute, -10, DATEADD(MINUTE, (p.HEURE / 100) * 60 + (p.HEURE % 100), p.DATE_CONS))
        AND m.DATE_CONSULTATION < DATEADD(minute, 10, DATEADD(MINUTE, (p.HEURE / 100) * 60 + (p.HEURE % 100), p.DATE_CONS))
    )
  )`,
			sql.Named("pid", patientID),
			sql.Named("id", planningID),
			sql.Named("start", out.StartsAt),
		)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
		}
		usedFallback = true
	}
	if len(hits) != 1 || !hits[0].id.Valid || hits[0].id.Int64 <= 0 {
		return out, nil
	}
	if usedFallback {
		unique, err := r.unlinkedChartMatchesOnlyThisPlanning(ctx, patientID, planningID, hits[0].id.Int64)
		if err != nil {
			return VisitResult{}, err
		}
		if !unique {
			return out, nil
		}
	}
	motID := hits[0].id
	recStatus, consStatus := hits[0].rec, hits[0].cons
	motif, history, examText, napKom := hits[0].motif, hits[0].history, hits[0].examText, hits[0].napKom
	extra, err := loadChartExtra(ctx, r.db, patientID, hits[0].id.Int64)
	if err != nil {
		return VisitResult{}, err
	}
	out.HasProtocol = true
	out.ProtocolLabel = protocolLabel(recStatus.String, consStatus.String)

	data22, err := r.loadVisitColumns(ctx, `
SELECT CAST(DIAGNOZ AS nvarchar(max)), CAST(KOMMENTARIJ AS nvarchar(max)), CAST(ITOG_ZABOLEVANIQ AS nvarchar(max))
FROM DATA22 WHERE MOTCONSU_ID = @mid`, motID.Int64, 3, "visit data22")
	if err != nil {
		return VisitResult{}, err
	}
	data24, err := r.loadVisitColumns(ctx, `
SELECT CAST(REKOMENDACII AS nvarchar(max)), CAST(NAZNAHENIQ_I_REKOMENDACII AS nvarchar(max)), CAST(PLAN_LEHENIQ AS nvarchar(max)), CAST(KOMMENTARIY_K_YAVKE2 AS nvarchar(max))
FROM DATA24 WHERE MOTCONSU_ID = @mid`, motID.Int64, 4, "visit data24")
	if err != nil {
		return VisitResult{}, err
	}

	out.Sections = assembleVisitSections(visitProtocolTexts{
		Complaints:       trimText(motif),
		History:          trimText(history),
		Exam:             trimText(examText),
		Diagnosis:        joinColumn(data22, 0, 1, 2),
		Therapy:          joinColumn(data24, 1),
		Regimen:          joinColumn(data24, 2),
		Recommendations:  joinColumn(data24, 0),
		FollowUp:         joinColumn(data24, 3),
		Referral:         trimText(napKom),
		GeneralAnamnesis: extra.GeneralAnamnesis,
		Epidemic:         extra.Epidemic,
		Procedures:       extra.Procedures,
	})
	out.SummaryText = joinSectionText(out.Sections)
	return out, nil
}

// visitMatchWindow is the half-open consultation window [start-10min, start+10min).
const visitMatchWindow = 10 * time.Minute

// consultationInPlanningWindow reports whether a chart time belongs to one booking.
// A consultation exactly ten minutes after the booking is outside the window.
func consultationInPlanningWindow(start, consultation time.Time) bool {
	if start.IsZero() || consultation.IsZero() {
		return false
	}
	from := start.Add(-visitMatchWindow)
	until := start.Add(visitMatchWindow)
	return !consultation.Before(from) && consultation.Before(until)
}

// unlinkedChartMatchesOnlyThisPlanning is the reverse of the time window: the chart is kept
// only when this booking is the single same-doctor appointment that window contains.
func (r *MeRepo) unlinkedChartMatchesOnlyThisPlanning(ctx context.Context, patientID, planningID, motID int64) (bool, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT TOP 2 p.PLANNING_ID
FROM PLANNING p
INNER JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
INNER JOIN MOTCONSU m ON m.MOTCONSU_ID = @mid AND m.PATIENTS_ID = p.PATIENTS_ID
WHERE p.PATIENTS_ID = @pid
  AND ISNULL(p.STATUS, 0) = 0
  AND ps.MEDECINS_ID = m.MEDECINS_ID
  AND (
    (
      p.DATE_START > DATEADD(minute, -10, m.DATE_CONSULTATION)
      AND p.DATE_START <= DATEADD(minute, 10, m.DATE_CONSULTATION)
    )
    OR (
      p.HEURE IS NOT NULL AND p.HEURE <> 0 AND p.DATE_CONS IS NOT NULL
      AND DATEADD(MINUTE, (p.HEURE / 100) * 60 + (p.HEURE % 100), p.DATE_CONS) > DATEADD(minute, -10, m.DATE_CONSULTATION)
      AND DATEADD(MINUTE, (p.HEURE / 100) * 60 + (p.HEURE % 100), p.DATE_CONS) <= DATEADD(minute, 10, m.DATE_CONSULTATION)
    )
  )`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	if err != nil {
		return false, fmt.Errorf("visit planning match: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return false, fmt.Errorf("visit planning match: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("visit planning match: %w", err)
	}
	return len(ids) == 1 && ids[0] == planningID, nil
}

func (r *MeRepo) loadVisitColumns(ctx context.Context, query string, motID int64, n int, label string) ([][]string, error) {
	rows, err := r.db.QueryContext(ctx, query, sql.Named("mid", motID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		vals := make([]sql.NullString, n)
		dest := make([]any, n)
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		line := make([]string, n)
		for i := range vals {
			line[i] = trimText(vals[i])
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return out, nil
}

func assembleVisitSections(t visitProtocolTexts) []VisitSection {
	specs := []struct {
		key   string
		title string
		text  string
	}{
		{"complaints", "Жалобы", t.Complaints},
		{"history", "Анамнез заболевания", t.History},
		{"general_anamnesis", "Общий анамнез", t.GeneralAnamnesis},
		{"epidemic", "Эпидемиологический анамнез", t.Epidemic},
		{"exam", "Осмотр", t.Exam},
		{"procedures", "Манипуляции", t.Procedures},
		{"diagnosis", "Диагноз", t.Diagnosis},
		{"therapy", "Медикаментозная терапия", t.Therapy},
		{"regimen", "Режим", t.Regimen},
		{"recommendations", "Рекомендации", t.Recommendations},
		{"follow_up", "Комментарий к явке", t.FollowUp},
		{"referral", "Направления", t.Referral},
	}
	out := make([]VisitSection, 0, len(specs))
	for _, spec := range specs {
		text := strings.TrimSpace(spec.text)
		if text == "" {
			continue
		}
		out = append(out, VisitSection{Key: spec.key, Title: spec.title, Text: text})
	}
	return out
}

func joinColumn(rows [][]string, indexes ...int) string {
	var parts []string
	for _, row := range rows {
		for _, idx := range indexes {
			if idx < 0 || idx >= len(row) {
				continue
			}
			if text := strings.TrimSpace(row[idx]); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return joinNonEmpty(parts)
}

func joinSectionText(sections []VisitSection) string {
	parts := make([]string, 0, len(sections))
	for _, section := range sections {
		parts = append(parts, section.Text)
	}
	return joinNonEmpty(parts)
}

func trimText(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return strings.TrimSpace(ns.String)
}

func joinNonEmpty(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p)
	}
	return b.String()
}

// chartExtra is the anamnesis text that exists on this MOTCONSU, never a guessed ZHIZN column.
type chartExtra struct {
	GeneralAnamnesis string
	Epidemic         string
	Procedures       string
}

// loadChartExtra reads allowlisted MOTCONSU columns after a catalog check.
// A column the catalog does not list is skipped. A failed catalog or column read fails the visit.
var loadChartExtra = loadVisitChartExtra

var motconsuExtraColumns = []string{"OBHIJ_ANAMNEZ", "EPIDANAMNEZ", "MANIPULQCII"}

func loadVisitChartExtra(ctx context.Context, db *sql.DB, patientID, motID int64) (chartExtra, error) {
	cols, err := motconsuExtraColumnsPresent(ctx, db)
	if err != nil {
		return chartExtra{}, fmt.Errorf("visit anamnesis: %w", errors.Join(ErrVisitSchema, err))
	}
	if len(cols) == 0 {
		return chartExtra{}, nil
	}
	selects := make([]string, len(cols))
	for i, col := range cols {
		selects[i] = "CAST(" + col + " AS nvarchar(max))"
	}
	row := db.QueryRowContext(ctx,
		"SELECT "+strings.Join(selects, ", ")+" FROM MOTCONSU WHERE MOTCONSU_ID = @mid AND PATIENTS_ID = @pid AND ISNULL(REC_STATUS,'') <> 'D'",
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	vals := make([]sql.NullString, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return chartExtra{}, nil
		}
		return chartExtra{}, fmt.Errorf("visit anamnesis: %w", err)
	}
	var extra chartExtra
	for i, col := range cols {
		text := trimText(vals[i])
		switch col {
		case "OBHIJ_ANAMNEZ":
			extra.GeneralAnamnesis = text
		case "EPIDANAMNEZ":
			extra.Epidemic = text
		case "MANIPULQCII":
			extra.Procedures = text
		default:
			return chartExtra{}, fmt.Errorf("visit anamnesis: %w", ErrVisitSchema)
		}
	}
	return extra, nil
}

var (
	extraColMu    sync.Mutex
	extraColReady bool
	extraColNames []string
)

func motconsuExtraColumnsPresent(ctx context.Context, db *sql.DB) ([]string, error) {
	extraColMu.Lock()
	defer extraColMu.Unlock()
	if extraColReady {
		return extraColNames, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT COLUMN_NAME
FROM INFORMATION_SCHEMA.COLUMNS
WHERE TABLE_SCHEMA = 'dbo' AND TABLE_NAME = 'MOTCONSU'
  AND COLUMN_NAME IN (N'OBHIJ_ANAMNEZ', N'EPIDANAMNEZ', N'MANIPULQCII')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]struct{}{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		found[strings.ToUpper(strings.TrimSpace(name))] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	present := make([]string, 0, len(motconsuExtraColumns))
	for _, candidate := range motconsuExtraColumns {
		if _, ok := found[candidate]; ok {
			present = append(present, candidate)
		}
	}
	extraColNames = present
	extraColReady = true
	return extraColNames, nil
}

func protocolLabel(recStatus, consStatus string) string {
	recStatus = strings.ToUpper(strings.TrimSpace(recStatus))
	consStatus = strings.ToUpper(strings.TrimSpace(consStatus))
	switch consStatus {
	case "C":
		return "Приём завершён"
	case "S":
		return "Приём начат"
	case "A":
		return "Приём прерван"
	}
	switch recStatus {
	case "A":
		return "Протокол подписан"
	case "W":
		return "Протокол без подписи"
	case "X", "D":
		return ""
	}
	if recStatus != "" || consStatus != "" {
		return "Протокол в ЭМК"
	}
	return ""
}
