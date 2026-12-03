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
	SummaryText   string // conclusion / recommendations / description; empty → UI placeholder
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

	parts := []string{
		trimText(motif),
		trimText(history),
		trimText(examText),
		trimText(napKom),
	}

	var diag, diagComment, itog sql.NullString
	err = r.db.QueryRowContext(ctx, `
SELECT TOP 1 DIAGNOZ, KOMMENTARIJ, ITOG_ZABOLEVANIQ
FROM DATA22 WHERE MOTCONSU_ID = @mid`,
		sql.Named("mid", motID.Int64),
	).Scan(&diag, &diagComment, &itog)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return VisitResult{}, fmt.Errorf("visit data22: %w", err)
	}
	if err == nil {
		parts = append(parts, trimText(diag), trimText(diagComment), trimText(itog))
	}

	var recom, nazn, plan, yavka sql.NullString
	err = r.db.QueryRowContext(ctx, `
SELECT TOP 1 REKOMENDACII, NAZNAHENIQ_I_REKOMENDACII, PLAN_LEHENIQ, KOMMENTARIY_K_YAVKE2
FROM DATA24 WHERE MOTCONSU_ID = @mid`,
		sql.Named("mid", motID.Int64),
	).Scan(&recom, &nazn, &plan, &yavka)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return VisitResult{}, fmt.Errorf("visit data24: %w", err)
	}
	if err == nil {
		parts = append(parts, trimText(recom), trimText(nazn), trimText(plan), trimText(yavka))
	}

	out.SummaryText = joinNonEmpty(parts)
	return out, nil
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
