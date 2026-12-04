package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrVisitNotFound means the planning row is missing or not owned by the patient.
var ErrVisitNotFound = errors.New("visit not found")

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
	Complaints      string
	History         string
	Exam            string
	Diagnosis       string
	Therapy         string
	Regimen         string
	Recommendations string
	FollowUp        string
	Referral        string
}

// VisitResultByPlanningID loads PLANNING (owner-checked) and optional MOTCONSU/DATA22/DATA24 texts (read-only).
// MOTCONSU is matched only by PLANNING_ID — never by date — so another visit the same day cannot leak text.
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
  CONVERT(varchar(16), p.DATE_START, 120),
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
	rows, err := r.db.QueryContext(ctx, `
SELECT TOP 2
  m.MOTCONSU_ID,
  ISNULL(m.REC_STATUS,''),
  ISNULL(m.CONS_STATUS,''),
  m.MOTIF_DE_CONSULTATION,
  m.ISTORIQ_ZABOLEVANIQ,
  m.OBHIJ_OSMOTR,
  m.NAPRAV_KOMMENT
FROM MOTCONSU m
WHERE m.PATIENTS_ID = @pid
  AND m.PLANNING_ID = @id
  AND ISNULL(m.REC_STATUS,'') <> 'D'`,
		sql.Named("pid", patientID),
		sql.Named("id", planningID),
	)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
	}
	defer rows.Close()

	type motHit struct {
		id       sql.NullInt64
		rec      sql.NullString
		cons     sql.NullString
		motif    sql.NullString
		history  sql.NullString
		examText sql.NullString
		napKom   sql.NullString
	}
	var hits []motHit
	for rows.Next() {
		var h motHit
		if err := rows.Scan(&h.id, &h.rec, &h.cons, &h.motif, &h.history, &h.examText, &h.napKom); err != nil {
			return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return VisitResult{}, fmt.Errorf("visit motconsu: %w", err)
	}
	if len(hits) != 1 || !hits[0].id.Valid || hits[0].id.Int64 <= 0 {
		return out, nil
	}
	motID := hits[0].id
	recStatus, consStatus := hits[0].rec, hits[0].cons
	motif, history, examText, napKom := hits[0].motif, hits[0].history, hits[0].examText, hits[0].napKom
	out.HasProtocol = true
	out.ProtocolLabel = protocolLabel(recStatus.String, consStatus.String)

	data22, err := r.loadVisitColumns(ctx, `
SELECT DIAGNOZ, KOMMENTARIJ, ITOG_ZABOLEVANIQ
FROM DATA22 WHERE MOTCONSU_ID = @mid`, motID.Int64, 3, "visit data22")
	if err != nil {
		return VisitResult{}, err
	}
	data24, err := r.loadVisitColumns(ctx, `
SELECT REKOMENDACII, NAZNAHENIQ_I_REKOMENDACII, PLAN_LEHENIQ, KOMMENTARIY_K_YAVKE2
FROM DATA24 WHERE MOTCONSU_ID = @mid`, motID.Int64, 4, "visit data24")
	if err != nil {
		return VisitResult{}, err
	}

	out.Sections = assembleVisitSections(visitProtocolTexts{
		Complaints:      trimText(motif),
		History:         trimText(history),
		Exam:            trimText(examText),
		Diagnosis:       joinColumn(data22, 0, 1, 2),
		Therapy:         joinColumn(data24, 1),
		Regimen:         joinColumn(data24, 2),
		Recommendations: joinColumn(data24, 0),
		FollowUp:        joinColumn(data24, 3),
		Referral:        trimText(napKom),
	})
	out.SummaryText = joinSectionText(out.Sections)
	return out, nil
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
		{"history", "Анамнез", t.History},
		{"exam", "Осмотр", t.Exam},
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
