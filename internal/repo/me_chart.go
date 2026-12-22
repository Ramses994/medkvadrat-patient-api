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
  ISNULL(m.PLANNING_ID, 0) AS PLANNING_ID,
  ISNULL(m.MODELS_ID, 0) AS MODELS_ID,
  ISNULL(m.REC_STATUS, '') AS REC_STATUS,
  CAST(ISNULL(m.PUBLISHED, 0) AS int) AS PUBLISHED,
  CAST(ISNULL(md.AUTO_PUBLIC, 0) AS int) AS AUTO_PUBLIC
FROM MOTCONSU m
LEFT JOIN MEDECINS d ON d.MEDECINS_ID = m.MEDECINS_ID
LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
WHERE m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')
  AND m.DATE_CONSULTATION IS NOT NULL
  AND m.DATE_CONSULTATION >= CONVERT(datetime, @from, 23)
  AND m.DATE_CONSULTATION < DATEADD(day, 1, CONVERT(datetime, @to, 23))
` + chartPublicationSQL + labModelExcludeSQL() + `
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
		var starts, startsFull, nom, prenom, patronyme, exam, rec sql.NullString
		var linked, modelsID sql.NullInt64
		var published, autoPublic bitInt
		if err := rows.Scan(&v.MotconsuID, &starts, &startsFull, &v.MedecinsID, &nom, &prenom, &patronyme, &exam, &linked, &modelsID, &rec, &published, &autoPublic); err != nil {
			return nil, fmt.Errorf("scan chart visit: %w", err)
		}
		if v.MotconsuID <= 0 {
			continue
		}
		if !chartPublished(rec.String, published == 1, autoPublic == 1) {
			continue
		}
		if isLabChart(modelsID.Int64, exam.String) {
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
	out := make([]PlanningVisit, 0, len(planning)+len(charts))
	out = append(out, planning...)
	visible := map[int64]int{}
	for i, row := range out {
		if row.PlanningID > 0 {
			visible[row.PlanningID] = i
		}
	}

	usedChart := map[int64]struct{}{}
	directCount := map[int64]int{}
	for _, chart := range charts {
		if chart.PlanningID > 0 {
			if _, ok := visible[chart.PlanningID]; ok {
				directCount[chart.PlanningID]++
			}
		}
	}
	for _, chart := range charts {
		if chart.MotconsuID <= 0 || chart.PlanningID <= 0 {
			continue
		}
		idx, ok := visible[chart.PlanningID]
		if !ok {
			continue
		}
		// Direct MOTCONSU.PLANNING_ID match: keep the planning row.
		// Two charts on the same booking are ambiguous and stay unmerged.
		if directCount[chart.PlanningID] == 1 {
			out[idx].MotconsuID = chart.MotconsuID
			usedChart[chart.MotconsuID] = struct{}{}
		}
	}

	planHits := map[int][]int{}
	chartHits := map[int][]int{}
	for ci, chart := range charts {
		if chart.MotconsuID <= 0 {
			continue
		}
		if _, used := usedChart[chart.MotconsuID]; used {
			continue
		}
		if chart.PlanningID > 0 {
			continue
		}
		chartAt, chartOK := visitClock(chart)
		if !chartOK {
			continue
		}
		for pi, plan := range out {
			if plan.PlanningID <= 0 || plan.MotconsuID > 0 {
				continue
			}
			if !sameDoctor(plan, chart) {
				continue
			}
			planAt, planOK := visitClock(plan)
			if !planOK || !chartInVisitWindow(planAt, chartAt) {
				continue
			}
			planHits[pi] = append(planHits[pi], ci)
			chartHits[ci] = append(chartHits[ci], pi)
		}
	}
	for pi, chartsIdx := range planHits {
		if len(chartsIdx) != 1 {
			continue
		}
		ci := chartsIdx[0]
		if len(chartHits[ci]) != 1 {
			continue
		}
		chart := charts[ci]
		out[pi].MotconsuID = chart.MotconsuID
		usedChart[chart.MotconsuID] = struct{}{}
	}

	for _, chart := range charts {
		if chart.MotconsuID <= 0 {
			continue
		}
		if _, used := usedChart[chart.MotconsuID]; used {
			continue
		}
		if chart.PlanningID > 0 {
			// Visible planning stayed unmatched because the direct link was ambiguous,
			// or the planning row failed the history gate. Keep the EMR chart and
			// clear the planning id so the result endpoint is not asked for a guess.
			chart.PlanningID = 0
		}
		out = append(out, chart)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].StartsAtFull > out[j].StartsAtFull
	})
	return out
}

func visitClock(v PlanningVisit) (time.Time, bool) {
	raw := strings.TrimSpace(v.StartsAtFull)
	if raw == "" {
		raw = strings.TrimSpace(v.StartsAt)
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func chartInVisitWindow(planAt, chartAt time.Time) bool {
	from := planAt.Add(-visitMatchWindow)
	until := planAt.Add(visitMatchWindow)
	return !chartAt.Before(from) && chartAt.Before(until)
}

func sameDoctor(a, b PlanningVisit) bool {
	return a.MedecinsID.Valid && b.MedecinsID.Valid && a.MedecinsID.Int64 > 0 && a.MedecinsID.Int64 == b.MedecinsID.Int64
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
	forms, err := loadChartStudyForms(ctx, r.db, patientID, motconsuID)
	if err != nil {
		return VisitResult{}, err
	}
	out.Sections = appendChartStudySections(out.Sections, forms)
	out.SummaryText = joinSectionText(out.Sections)
	return withExtras()
}
