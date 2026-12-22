package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrVisitNotFound means the planning row is missing or not owned by the patient.
var ErrVisitNotFound = errors.New("visit not found")

// ErrVisitSchema means the column catalog could not be read. The visit stays an error.
var ErrVisitSchema = errors.New("visit schema")

// errChartUnavailable means the chart vanished or lost publication between reads.
// The visit stays a header without a protocol and without a time fallback.
var errChartUnavailable = errors.New("visit chart unavailable")

// VisitResult is a patient-safe summary of an EMR visit linked to a PLANNING row or chart.
type VisitResult struct {
	PlanningID    int64
	MotconsuID    int64
	StartsAt      string
	BranchID      int
	BranchCode    string
	DoctorName    string
	PlExamID      int64
	ExamName      string
	Arrived       bool
	HasProtocol   bool
	ProtocolLabel string // human-readable EMR status; empty when unknown
	SummaryText   string // joined non-empty sections; empty → UI placeholder
	Sections      []VisitSection
	Services      []VisitService
	Referrals     []VisitReferral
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
	DiagnosisBasis   string
	DiagnosisOutcome string
	DiagnosisComment string
	Therapy          string
	Recommendations  string
	Orders           string
	TreatmentPlan    string
	FollowUp         string
	NextVisit        string
	ReturnComment    string
	Referral         string
	GeneralAnamnesis string
	Epidemic         string
	Procedures       string
}

// VisitResultByPlanningID loads PLANNING (owner-checked) and optional MOTCONSU/DATA22/DATA24 texts (read-only).
// A live MOTCONSU with this PLANNING_ID wins. When that id is empty, one chart in the half-open
// window [booking-30min, booking+30min) may be used, and only when that chart matches this booking
// alone for the same doctor. Any tie stays without a protocol.
func (r *MeRepo) VisitResultByPlanningID(ctx context.Context, patientID, planningID int64) (VisitResult, error) {
	if patientID <= 0 || planningID <= 0 {
		return VisitResult{}, ErrVisitNotFound
	}
	var out VisitResult
	var arrived bitInt
	var starts sql.NullString
	var nom, prenom, patronyme, examWeb, exam sql.NullString
	var plExamID sql.NullInt64
	err := r.db.QueryRowContext(ctx, `
SELECT
  p.PLANNING_ID,
  CONVERT(varchar(19), `+visitAnchorExpr+`, 120),
  ISNULL(o.FM_ORG_ID, 0),
  ISNULL(o.CODE, ''),
  ISNULL(m.NOM,''), ISNULL(m.PRENOM,''), ISNULL(m.PATRONYME,''),
  ISNULL(p.PL_EXAM_ID, 0),
  ISNULL(ex.WEB_NAME, ''),
  ISNULL(ex.NAME, ''),
  CAST(ISNULL(p.PATIENT_ARRIVEE, 0) AS int)
FROM PLANNING p
LEFT JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
LEFT JOIN FM_ORG o ON o.FM_ORG_ID = ps.FM_INTORG_ID
LEFT JOIN MEDECINS m ON m.MEDECINS_ID = ps.MEDECINS_ID
LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
WHERE p.PLANNING_ID = @id
  AND p.PATIENTS_ID = @pid`+planningHistoryVisibilitySQL(),
		sql.Named("id", planningID),
		sql.Named("pid", patientID),
	).Scan(
		&out.PlanningID, &starts, &out.BranchID, &out.BranchCode,
		&nom, &prenom, &patronyme, &plExamID, &examWeb, &exam, &arrived,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return VisitResult{}, ErrVisitNotFound
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("visit planning: %w", err)
	}
	if starts.Valid {
		out.StartsAt = starts.String
	}
	out.DoctorName = DoctorDisplayName(nom.String, prenom.String, patronyme.String)
	out.PlExamID = plExamID.Int64
	out.ExamName = DisplayService(examWeb.String, exam.String)
	out.Arrived = arrived != 0
	visitDay := visitDayFromStartsAt(out.StartsAt)
	motID := int64(0)
	withExtras := func() (VisitResult, error) {
		out.Services = []VisitService{}
		out.Referrals = []VisitReferral{}
		dayUnique := false
		if visitDay.Valid {
			unique, uerr := planningDayUnique(ctx, r.db, patientID, planningID, visitDay)
			if uerr != nil {
				logVisitExtra("visit_day_unique", patientID, planningID)
			} else {
				dayUnique = unique
			}
		}
		services, serr := loadVisitServices(ctx, r.db, patientID, planningID, motID, visitDay, dayUnique)
		if serr != nil {
			logVisitExtra("visit_services", patientID, planningID)
		} else if services != nil {
			out.Services = services
		}
		referrals, rerr := loadVisitReferrals(ctx, r.db, patientID, planningID, motID, visitDay, dayUnique)
		if rerr != nil {
			logVisitExtra("visit_referrals", patientID, planningID)
		} else if referrals != nil {
			out.Referrals = referrals
		}
		return out, nil
	}

	// TOP 2 detects an ambiguous visit: more than one live MOTCONSU row must not pick a protocol.
	const motSelect = `
SELECT TOP 2
  m.MOTCONSU_ID,
  ISNULL(m.REC_STATUS,''),
  ISNULL(m.CONS_STATUS,''),
  CAST(ISNULL(m.PUBLISHED, 0) AS int),
  CAST(ISNULL(md.AUTO_PUBLIC, 0) AS int),
  CAST(m.MOTIF_DE_CONSULTATION AS nvarchar(max)),
  CAST(m.ISTORIQ_ZABOLEVANIQ AS nvarchar(max)),
  CAST(m.OBHIJ_OSMOTR AS nvarchar(max)),
  CAST(m.NAPRAV_KOMMENT AS nvarchar(max))
FROM MOTCONSU m
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')`
	type motHit struct {
		id         sql.NullInt64
		rec        sql.NullString
		cons       sql.NullString
		published  bitInt
		autoPublic bitInt
		motif      textValue
		history    textValue
		examText   textValue
		napKom     textValue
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
			if qerr = rows.Scan(&h.id, &h.rec, &h.cons, &h.published, &h.autoPublic, &h.motif, &h.history, &h.examText, &h.napKom); qerr != nil {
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
		hits = nil
		err = nil
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
	}
	usedFallback := false
	// A live direct chart, published or not, blocks the time fallback.
	if len(hits) == 0 {
		// Empty PLANNING_ID only. Anchor is DATE_START, or HEURE on DATE_CONS when DATE_START is absent.
		// The window is [anchor-10min, anchor+10min). The doctor must be the schedule resource.
		hits, err = loadHits(motSelect+`
  AND (m.PLANNING_ID IS NULL OR m.PLANNING_ID = 0)
  AND EXISTS (
    SELECT 1
    FROM PLANNING p
    INNER JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
    WHERE p.PLANNING_ID = @id
      AND p.PATIENTS_ID = @pid
      AND ps.MEDECINS_ID IS NOT NULL
      AND ps.MEDECINS_ID > 0
      AND m.MEDECINS_ID = ps.MEDECINS_ID
      AND `+visitInSlotSQL+`
  )`,
			sql.Named("pid", patientID),
			sql.Named("id", planningID),
		)
		if errors.Is(err, sql.ErrNoRows) {
			return withExtras()
		}
		if err != nil {
			return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
		}
		usedFallback = true
	}
	if len(hits) != 1 || !hits[0].id.Valid || hits[0].id.Int64 <= 0 {
		return withExtras()
	}
	if !chartPublished(hits[0].rec.String, hits[0].published == 1, hits[0].autoPublic == 1) {
		return withExtras()
	}
	if usedFallback {
		unique, err := r.unlinkedChartMatchesOnlyThisPlanning(ctx, patientID, planningID, hits[0].id.Int64)
		if err != nil {
			return VisitResult{}, err
		}
		if !unique {
			return withExtras()
		}
	}
	motID = hits[0].id.Int64
	recStatus, consStatus := hits[0].rec, hits[0].cons
	motif, history, examText, napKom := hits[0].motif, hits[0].history, hits[0].examText, hits[0].napKom
	extra, err := loadChartExtra(ctx, r.db, patientID, motID)
	if errors.Is(err, errChartUnavailable) {
		// Chart is not patient-visible: do not bind extras by MOTCONSU_ID.
		motID = 0
		return withExtras()
	}
	if err != nil {
		return VisitResult{}, err
	}
	out.HasProtocol = true
	out.ProtocolLabel = protocolLabel(recStatus.String, consStatus.String)

	data22, err := r.loadData22(ctx, patientID, motID)
	if err != nil {
		return VisitResult{}, err
	}
	data24, err := r.loadData24(ctx, patientID, motID)
	if err != nil {
		return VisitResult{}, err
	}

	out.Sections = assembleVisitSections(visitProtocolTexts{
		Complaints:       trimText(motif),
		History:          trimText(history),
		Exam:             trimText(examText),
		Diagnosis:        joinData22(data22, func(row data22Line) string { return row.Diagnosis }),
		DiagnosisBasis:   joinData22(data22, func(row data22Line) string { return row.Basis }),
		DiagnosisOutcome: joinData22(data22, func(row data22Line) string { return row.Outcome }),
		DiagnosisComment: joinData22(data22, func(row data22Line) string { return row.Comment }),
		Therapy:          joinData24(data24, func(row data24Line) string { return row.Therapy }),
		Recommendations:  joinData24(data24, func(row data24Line) string { return row.Recommendations }),
		Orders:           joinData24(data24, func(row data24Line) string { return row.Orders }),
		TreatmentPlan:    joinData24(data24, func(row data24Line) string { return row.Plan }),
		FollowUp:         joinData24(data24, func(row data24Line) string { return formatChartTime(row.ReturnAt) }),
		NextVisit:        joinData24(data24, func(row data24Line) string { return formatChartTime(row.NextAt) }),
		ReturnComment:    joinData24(data24, func(row data24Line) string { return row.ReturnComment }),
		Referral:         trimText(napKom),
		GeneralAnamnesis: extra.GeneralAnamnesis,
		Epidemic:         extra.Epidemic,
		Procedures:       extra.Procedures,
	})
	forms, err := loadChartStudyForms(ctx, r.db, patientID, motID)
	if err != nil {
		return VisitResult{}, err
	}
	out.Sections = appendChartStudySections(out.Sections, forms)
	out.SummaryText = joinSectionText(out.Sections)
	return withExtras()
}

// visitMatchWindow is the half-open consultation window [start-30min, start+30min).
const visitMatchWindow = 30 * time.Minute

// visitAnchorExpr is the one booking clock used by the header and both searches.
// DATE_START wins. Otherwise the calendar date of DATE_CONS (its clock is not added again)
// plus a valid HEURE: 0..2359, hour under 24, minute under 60. NULL means no time match.
const visitAnchorExpr = `(CASE
  WHEN p.DATE_START IS NOT NULL THEN p.DATE_START
  WHEN p.DATE_CONS IS NOT NULL
    AND p.HEURE IS NOT NULL
    AND p.HEURE BETWEEN 0 AND 2359
    AND (p.HEURE / 100) < 24
    AND (p.HEURE % 100) < 60
  THEN DATEADD(MINUTE, (p.HEURE / 100) * 60 + (p.HEURE % 100), CAST(CAST(p.DATE_CONS AS date) AS datetime))
  ELSE NULL
END)`

// visitCalendarDayExpr is the calendar day of a booking for day-uniqueness checks.
// DATE_START wins; otherwise DATE_CONS counts even when HEURE is missing or invalid.
const visitCalendarDayExpr = `(CASE
  WHEN p.DATE_START IS NOT NULL THEN CAST(p.DATE_START AS date)
  WHEN p.DATE_CONS IS NOT NULL THEN CAST(p.DATE_CONS AS date)
  ELSE NULL
END)`

// visitInSlotSQL is the same half-open comparison in the forward and reverse search.
const visitInSlotSQL = `
  ` + visitAnchorExpr + ` IS NOT NULL
  AND m.DATE_CONSULTATION >= DATEADD(minute, -30, ` + visitAnchorExpr + `)
  AND m.DATE_CONSULTATION < DATEADD(minute, 30, ` + visitAnchorExpr + `)`

// consultationInPlanningWindow reports whether a chart time belongs to one booking.
// A consultation exactly thirty minutes after the booking is outside the window.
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
  AND `+visitInSlotSQL,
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

type data22Line struct {
	Diagnosis string
	Basis     string
	Outcome   string
	Comment   string
}

type data24Line struct {
	Therapy         string
	Recommendations string
	Orders          string
	Plan            string
	ReturnAt        sql.NullTime
	NextAt          sql.NullTime
	ReturnComment   string
}

func (r *MeRepo) loadData22(ctx context.Context, patientID, motID int64) ([]data22Line, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
  CAST(d.DIAGNOZ AS nvarchar(max)),
  CAST(d.DIAGNOZ_STROKA AS nvarchar(max)),
  CAST(d.OBOSNOVANIE_DIAGNOZA AS nvarchar(max)),
  CAST(d.ITOG_ZABOLEVANIQ AS nvarchar(max)),
  CAST(d.KOMMENTARIJ AS nvarchar(max)),
  ISNULL(CAST(c.DESCRIPTION AS nvarchar(max)), ''),
  ISNULL(CAST(c.CODE AS nvarchar(max)), '')
FROM DATA22 d
LEFT JOIN CIM10 c ON c.CIM10_ID = d.SS_LKA_CIM10
WHERE d.MOTCONSU_ID = @mid AND d.PATIENTS_ID = @pid
ORDER BY d.N_LINE, d.DATA22_ID`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("visit data22: %w", err)
	}
	defer rows.Close()
	var out []data22Line
	for rows.Next() {
		var diagnosis, diagnosisLine, basis, outcome, comment, cimDesc, cimCode textValue
		if err := rows.Scan(&diagnosis, &diagnosisLine, &basis, &outcome, &comment, &cimDesc, &cimCode); err != nil {
			return nil, fmt.Errorf("visit data22: %w", err)
		}
		chosen := chooseDiagnosisSource(trimText(diagnosis), trimText(diagnosisLine))
		out = append(out, data22Line{
			Diagnosis: resolveDiagnosisText(chosen, trimText(cimDesc), trimText(cimCode)),
			Basis:     trimText(basis),
			Outcome:   trimText(outcome),
			Comment:   trimText(comment),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit data22: %w", err)
	}
	return out, nil
}

// looksNumericCode reports whether s is only ASCII digits (a bare catalog id, not visible text).
func looksNumericCode(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// chooseDiagnosisSource picks visible EMR text from DIAGNOZ / DIAGNOZ_STROKA.
// A numeric DIAGNOZ must not displace filled non-numeric DIAGNOZ_STROKA text.
func chooseDiagnosisSource(diagnoz, stroka string) string {
	if diagnoz != "" && !looksNumericCode(diagnoz) {
		return diagnoz
	}
	if stroka != "" && !looksNumericCode(stroka) {
		return stroka
	}
	if diagnoz != "" {
		return diagnoz
	}
	return stroka
}

// resolveDiagnosisText keeps visible EMR text; a bare numeric code may use CIM10 DESCRIPTION/CODE.
func resolveDiagnosisText(chosen, cimDescription, cimCode string) string {
	if !looksNumericCode(chosen) {
		return chosen
	}
	if cimDescription != "" {
		return cimDescription
	}
	if cimCode != "" {
		return cimCode
	}
	return chosen
}

func (r *MeRepo) loadData24(ctx context.Context, patientID, motID int64) ([]data24Line, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
  CAST(MEDIKAMENTOZNAQ_TERAPIQ AS nvarchar(max)),
  CAST(REKOMENDACII AS nvarchar(max)),
  CAST(NAZNAHENIQ_I_REKOMENDACII AS nvarchar(max)),
  CAST(PLAN_LEHENIQ AS nvarchar(max)),
  QVKA_K_VRAHU,
  SLEDUYUSCHAYA_YAVKA,
  CAST(KOMMENTARIY_K_YAVKE2 AS nvarchar(max))
FROM DATA24
WHERE MOTCONSU_ID = @mid AND PATIENTS_ID = @pid
ORDER BY DATA24_ID`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("visit data24: %w", err)
	}
	defer rows.Close()
	var out []data24Line
	for rows.Next() {
		var therapy, recommendations, orders, plan, returnComment textValue
		var returnAt, nextAt sql.NullTime
		if err := rows.Scan(&therapy, &recommendations, &orders, &plan, &returnAt, &nextAt, &returnComment); err != nil {
			return nil, fmt.Errorf("visit data24: %w", err)
		}
		out = append(out, data24Line{
			Therapy:         trimText(therapy),
			Recommendations: trimText(recommendations),
			Orders:          trimText(orders),
			Plan:            trimText(plan),
			ReturnAt:        returnAt,
			NextAt:          nextAt,
			ReturnComment:   trimText(returnComment),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit data24: %w", err)
	}
	return out, nil
}

func joinData22(rows []data22Line, pick func(data22Line) string) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, pick(row))
	}
	return joinNonEmpty(parts)
}

func joinData24(rows []data24Line, pick func(data24Line) string) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, pick(row))
	}
	return joinNonEmpty(parts)
}

// formatChartTime shows a date. Midnight stays a date: the column does not confirm a clock time.
func formatChartTime(value sql.NullTime) string {
	if !value.Valid || value.Time.IsZero() {
		return ""
	}
	t := value.Time
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format("02.01.2006")
	}
	return t.Format("02.01.2006 15:04")
}

// chartPublished is the cabinet rule for showing a chart (variant C).
// The record must be signed (A) or not require a signature (W).
// Visibility also needs PUBLISHED = 1 or MODELS.AUTO_PUBLIC = 1 for the chart model.
// CONS_STATUS alone, including a completed visit, does not publish the document.
func chartPublished(recStatus string, published, autoPublic bool) bool {
	if !published && !autoPublic {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(recStatus)) {
	case "A", "W":
		return true
	default:
		return false
	}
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
		{"diagnosis_basis", "Обоснование диагноза", t.DiagnosisBasis},
		{"diagnosis_outcome", "Итог заболевания", t.DiagnosisOutcome},
		{"diagnosis_comment", "Комментарий к диагнозу", t.DiagnosisComment},
		{"therapy", "Медикаментозная терапия", t.Therapy},
		{"recommendations", "Рекомендации", t.Recommendations},
		{"orders", "Назначения и рекомендации", t.Orders},
		{"treatment_plan", "План лечения", t.TreatmentPlan},
		{"follow_up", "Явка к врачу", t.FollowUp},
		{"next_visit", "Следующая явка", t.NextVisit},
		{"return_comment", "Комментарий к явке", t.ReturnComment},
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

func joinSectionText(sections []VisitSection) string {
	parts := make([]string, 0, len(sections))
	for _, section := range sections {
		parts = append(parts, section.Text)
	}
	return joinNonEmpty(parts)
}

var errVisitText = errors.New("visit text")

// textValue accepts the string and byte forms the SQL driver returns for nvarchar(max).
type textValue struct {
	Valid  bool
	String string
}

func (t *textValue) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*t = textValue{}
		return nil
	case string:
		*t = textValue{Valid: true, String: v}
		return nil
	case []byte:
		*t = textValue{Valid: true, String: string(v)}
		return nil
	default:
		return errVisitText
	}
}

func trimText(ns textValue) string {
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

// loadChartExtra reads the confirmed anamnesis columns. A failed read fails the visit.
var loadChartExtra = loadVisitChartExtra

func loadVisitChartExtra(ctx context.Context, db *sql.DB, patientID, motID int64) (chartExtra, error) {
	var general, epidemic, procedures textValue
	var rec sql.NullString
	var published bitInt
	var autoPublic bitInt
	err := db.QueryRowContext(ctx, `
SELECT
  CAST(m.OBHIJ_ANAMNEZ AS nvarchar(max)),
  CAST(m.EPIDANAMNEZ AS nvarchar(max)),
  CAST(m.MANIPULQCII AS nvarchar(max)),
  ISNULL(m.REC_STATUS,''),
  CAST(ISNULL(m.PUBLISHED, 0) AS int),
  CAST(ISNULL(md.AUTO_PUBLIC, 0) AS int)
FROM MOTCONSU m
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE m.MOTCONSU_ID = @mid
  AND m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')`,
		sql.Named("mid", motID),
		sql.Named("pid", patientID),
	).Scan(&general, &epidemic, &procedures, &rec, &published, &autoPublic)
	if errors.Is(err, sql.ErrNoRows) {
		return chartExtra{}, errChartUnavailable
	}
	if err != nil {
		return chartExtra{}, fmt.Errorf("visit anamnesis: %w", errors.Join(ErrVisitSchema, err))
	}
	if !chartPublished(rec.String, published == 1, autoPublic == 1) {
		return chartExtra{}, errChartUnavailable
	}
	return chartExtra{
		GeneralAnamnesis: trimText(general),
		Epidemic:         trimText(epidemic),
		Procedures:       trimText(procedures),
	}, nil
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
