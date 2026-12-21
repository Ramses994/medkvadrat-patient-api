package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

func chartVisitsSQL() string {
	return `
SELECT TOP (2000)
  m.MOTCONSU_ID,
  CONVERT(varchar(16), m.DATE_CONSULTATION, 120) AS STARTS_AT,
  CONVERT(varchar(19), m.DATE_CONSULTATION, 120) AS STARTS_AT_FULL,
  m.MEDECINS_ID,
  ISNULL(d.NOM,''),
  ISNULL(d.PRENOM,''),
  ISNULL(d.PATRONYME,''),
  ISNULL(md.ModeleName, '') AS EXAM_NAME,
  ISNULL(m.PLANNING_ID, 0) AS PLANNING_ID
FROM MOTCONSU m
LEFT JOIN MEDECINS d ON d.MEDECINS_ID = m.MEDECINS_ID
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')
  AND m.DATE_CONSULTATION IS NOT NULL
  AND CAST(m.DATE_CONSULTATION AS date) >= CONVERT(date, @from, 23)
  AND CAST(m.DATE_CONSULTATION AS date) <= CONVERT(date, @to, 23)
ORDER BY m.DATE_CONSULTATION DESC`
}

func (r *MeRepo) chartVisits(ctx context.Context, patientID int64, from, to time.Time) ([]PlanningVisit, error) {
	if patientID <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, chartVisitsSQL(),
		sql.Named("pid", patientID),
		sql.Named("from", from.Format("2006-01-02")),
		sql.Named("to", to.Format("2006-01-02")),
	)
	if err != nil {
		return nil, fmt.Errorf("query chart visits: %w", err)
	}
	defer rows.Close()
	out := make([]PlanningVisit, 0)
	for rows.Next() {
		var v PlanningVisit
		var starts, startsFull, nom, prenom, patronyme, exam sql.NullString
		var linked sql.NullInt64
		if err := rows.Scan(&v.MotconsuID, &starts, &startsFull, &v.MedecinsID, &nom, &prenom, &patronyme, &exam, &linked); err != nil {
			return nil, fmt.Errorf("scan chart visit: %w", err)
		}
		if v.MotconsuID <= 0 {
			continue
		}
		if starts.Valid {
			v.StartsAt = starts.String
		}
		if startsFull.Valid {
			v.StartsAtFull = startsFull.String
		}
		v.Arrived = 1
		v.DoctorName = DoctorDisplayName(nom.String, prenom.String, patronyme.String)
		v.ExamName = strings.TrimSpace(exam.String)
		if linked.Valid {
			v.PlanningID = linked.Int64
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func mergeChartVisits(planning, charts []PlanningVisit) []PlanningVisit {
	seenPlanning := map[int64]struct{}{}
	for _, row := range planning {
		if row.PlanningID > 0 {
			seenPlanning[row.PlanningID] = struct{}{}
		}
	}
	out := make([]PlanningVisit, 0, len(planning)+len(charts))
	out = append(out, planning...)
	for _, chart := range charts {
		if chart.PlanningID > 0 {
			if _, ok := seenPlanning[chart.PlanningID]; ok {
				continue
			}
			// Planning row exists but failed the history gate: keep the EMR chart,
			// without exposing a planning id the result endpoint would refuse.
			chart.PlanningID = 0
		}
		out = append(out, chart)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].StartsAtFull > out[j].StartsAtFull
	})
	return out
}

// VisitResultByMotconsuID loads an EMR chart owned by patientID.
func (r *MeRepo) VisitResultByMotconsuID(ctx context.Context, patientID, motconsuID int64) (VisitResult, error) {
	if patientID <= 0 || motconsuID <= 0 {
		return VisitResult{}, ErrVisitNotFound
	}
	var out VisitResult
	out.MotconsuID = motconsuID
	out.Arrived = true
	var starts sql.NullString
	var nom, prenom, patronyme, exam sql.NullString
	var rec, cons sql.NullString
	var published, autoPublic bitInt
	var motif, history, examText, napKom textValue
	err := r.db.QueryRowContext(ctx, `
SELECT
  CONVERT(varchar(19), m.DATE_CONSULTATION, 120),
  ISNULL(d.NOM,''), ISNULL(d.PRENOM,''), ISNULL(d.PATRONYME,''),
  ISNULL(md.ModeleName, ''),
  ISNULL(m.REC_STATUS,''),
  ISNULL(m.CONS_STATUS,''),
  CAST(ISNULL(m.PUBLISHED, 0) AS int),
  CAST(ISNULL(md.AUTO_PUBLIC, 0) AS int),
  CAST(m.MOTIF_DE_CONSULTATION AS nvarchar(max)),
  CAST(m.ISTORIQ_ZABOLEVANIQ AS nvarchar(max)),
  CAST(m.OBHIJ_OSMOTR AS nvarchar(max)),
  CAST(m.NAPRAV_KOMMENT AS nvarchar(max))
FROM MOTCONSU m
LEFT JOIN MEDECINS d ON d.MEDECINS_ID = m.MEDECINS_ID
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE m.MOTCONSU_ID = @mid
  AND m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')`,
		sql.Named("mid", motconsuID),
		sql.Named("pid", patientID),
	).Scan(&starts, &nom, &prenom, &patronyme, &exam, &rec, &cons, &published, &autoPublic, &motif, &history, &examText, &napKom)
	if errors.Is(err, sql.ErrNoRows) {
		return VisitResult{}, ErrVisitNotFound
	}
	if err != nil {
		return VisitResult{}, fmt.Errorf("chart visit: %w", err)
	}
	if starts.Valid {
		out.StartsAt = starts.String
	}
	out.DoctorName = DoctorDisplayName(nom.String, prenom.String, patronyme.String)
	out.ExamName = strings.TrimSpace(exam.String)
	out.Services = []VisitService{}
	out.Referrals = []VisitReferral{}
	visitDay := visitDayFromStartsAt(out.StartsAt)
	withExtras := func() (VisitResult, error) {
		services, serr := loadVisitServices(ctx, r.db, patientID, 0, motconsuID, visitDay, false)
		if serr == nil && services != nil {
			out.Services = services
		}
		referrals, rerr := loadVisitReferrals(ctx, r.db, patientID, 0, motconsuID, visitDay, false)
		if rerr == nil && referrals != nil {
			out.Referrals = referrals
		}
		return out, nil
	}
	if !chartPublished(rec.String, published == 1, autoPublic == 1) {
		return withExtras()
	}
	extra, err := loadChartExtra(ctx, r.db, patientID, motconsuID)
	if errors.Is(err, errChartUnavailable) {
		return withExtras()
	}
	if err != nil {
		return VisitResult{}, err
	}
	out.HasProtocol = true
	out.ProtocolLabel = protocolLabel(rec.String, cons.String)
	data22, err := r.loadData22(ctx, patientID, motconsuID)
	if err != nil {
		return VisitResult{}, err
	}
	data24, err := r.loadData24(ctx, patientID, motconsuID)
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
	out.SummaryText = joinSectionText(out.Sections)
	return withExtras()
}
