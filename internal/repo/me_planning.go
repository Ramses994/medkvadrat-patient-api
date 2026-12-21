package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PlanningVisit is one PLANNING or unlinked MOTCONSU row for the patient cabinet (read-only).
type PlanningVisit struct {
	PlanningID   int64
	MotconsuID   int64
	StartsAt     string // minute precision, display only
	StartsAtFull string // DATE_START with seconds: state boundary and ApptVersion
	DurationMin  int
	Cancelled    int
	Arrived      int
	BranchID     int
	BranchCode   string
	MedecinsID   sql.NullInt64
	DoctorName   string
	PlSubjID     int64
	PlExamID     int64
	ExamWebName  string
	ExamName     string
	Confirmation *string
}

// planningVisitSelect builds the shared PLANNING projection.
// The TOP limit is concatenated as digits only: visitAnchorExpr contains SQL "%"
// (HEURE % 100), so fmt.Sprintf must never format the full statement.
func planningVisitSelect(limit int) string {
	if limit <= 0 {
		limit = 1
	}
	// Display and sort use the same booking clock as the visit protocol:
	// DATE_START, else calendar DATE_CONS + valid HEURE. NULL DATE_START must scan safely.
	return `
SELECT TOP (` + strconv.Itoa(limit) + `)
  p.PLANNING_ID,
  CONVERT(varchar(16), ` + visitAnchorExpr + `, 120) AS STARTS_AT,
  CONVERT(varchar(19), ` + visitAnchorExpr + `, 120) AS STARTS_AT_FULL,
  ISNULL(p.DUREE, 0) AS DURATION_MIN,
  CAST(ISNULL(p.CANCELLED, 0) AS int) AS CANCELLED,
  CAST(ISNULL(p.PATIENT_ARRIVEE, 0) AS int) AS ARRIVED,
  ISNULL(o.FM_ORG_ID, 0) AS BRANCH_ID,
  ISNULL(o.CODE, '') AS BRANCH_CODE,
  ps.MEDECINS_ID,
  ISNULL(m.NOM,''),
  ISNULL(m.PRENOM,''),
  ISNULL(m.PATRONYME,''),
  ISNULL(p.PL_SUBJ_ID, 0) AS PL_SUBJ_ID,
  ISNULL(p.PL_EXAM_ID, 0) AS PL_EXAM_ID,
  ISNULL(ex.WEB_NAME, '') AS EXAM_WEB_NAME,
  ISNULL(ex.NAME, '') AS EXAM_NAME
FROM PLANNING p
LEFT JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
LEFT JOIN FM_ORG o ON o.FM_ORG_ID = ps.FM_INTORG_ID
LEFT JOIN MEDECINS m ON m.MEDECINS_ID = ps.MEDECINS_ID
LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
`
}

func planningAppointmentsSQL(kind string) (string, error) {
	var window, order string
	switch kind {
	case "", "upcoming":
		window = `p.DATE_START >= CONVERT(datetime, @now, 126) AND p.DATE_START < DATEADD(day, 180, CONVERT(datetime, @now, 126))`
		order = `ORDER BY p.DATE_START`
	case "past":
		window = `p.DATE_START < CONVERT(datetime, @now, 126)`
		order = `ORDER BY p.DATE_START DESC`
	default:
		return "", fmt.Errorf("invalid kind")
	}
	limit := 200
	if kind == "past" {
		limit = 2000
	}
	return planningVisitSelect(limit) + `
WHERE p.PATIENTS_ID = @pid
  AND ISNULL(p.STATUS, 0) = 0
  AND ` + window + `
` + order, nil
}

// planningHistoryVisibilitySQL is the shared SELECT-only gate for history list and visit result.
// Waitlist exam ids are applied in Go via IsWaitlistExam (name LIKE already covered here).
func planningHistoryVisibilitySQL() string {
	return `
  AND ISNULL(p.STATUS, 0) = 0
  AND ISNULL(p.CANCELLED, 0) = 0
  AND ISNULL(p.PATIENT_ARRIVEE, 0) = 1
  AND ps.MEDECINS_ID IS NOT NULL AND ps.MEDECINS_ID > 0
  AND ISNULL(ex.NAME, '') NOT LIKE N'%ожидан%'`
}

func planningVisitsSQL() string {
	// History feed: arrived visits only — no cancelled, no waitlist, doctor assigned.
	// Diagnostic PDFs stay on GET /api/me/studies, not here.
	return planningVisitSelect(5000) + `
WHERE p.PATIENTS_ID = @pid` + planningHistoryVisibilitySQL() + `
  AND ` + visitCalendarDayExpr + ` >= CONVERT(date, @from, 23)
  AND ` + visitCalendarDayExpr + ` <= CONVERT(date, @to, 23)
ORDER BY ` + visitAnchorExpr + ` DESC`
}

// PlanningAppointments lists upcoming or past PLANNING rows for one patient.
func (r *MeRepo) PlanningAppointments(ctx context.Context, patientID int64, now time.Time, kind string) ([]PlanningVisit, error) {
	nowBound := now.In(moscowLocation()).Format(mssqlReminderBoundLayout)
	q, err := planningAppointmentsSQL(kind)
	if err != nil {
		return nil, err
	}
	return scanPlanningVisits(ctx, r.db, q, sql.Named("pid", patientID), sql.Named("now", nowBound))
}

// PlanningVisits lists arrivals (PATIENT_ARRIVEE=1) in a DATE_CONS window, newest first.
// Unlinked EMR charts for the same patient are merged so a second card is not empty
// when PLANNING rows fail the history visibility gate.
func (r *MeRepo) PlanningVisits(ctx context.Context, patientID int64, from, to time.Time) ([]PlanningVisit, error) {
	rows, err := scanPlanningVisits(ctx, r.db, planningVisitsSQL(),
		sql.Named("pid", patientID),
		sql.Named("from", from.Format("2006-01-02")),
		sql.Named("to", to.Format("2006-01-02")),
	)
	if err != nil {
		return nil, err
	}
	charts, err := r.chartVisits(ctx, patientID, from, to)
	if err != nil {
		return nil, err
	}
	return mergeChartVisits(rows, charts), nil
}

func scanPlanningVisits(ctx context.Context, db *sql.DB, q string, args ...any) ([]PlanningVisit, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query planning visits: %w", err)
	}
	defer rows.Close()
	out := make([]PlanningVisit, 0)
	for rows.Next() {
		var v PlanningVisit
		var cancelled, arrived bitInt
		var starts, startsFull, nom, prenom, patronyme, examWeb, exam sql.NullString
		if err := rows.Scan(
			&v.PlanningID, &starts, &startsFull, &v.DurationMin, &cancelled, &arrived,
			&v.BranchID, &v.BranchCode, &v.MedecinsID, &nom, &prenom, &patronyme, &v.PlSubjID, &v.PlExamID, &examWeb, &exam,
		); err != nil {
			return nil, fmt.Errorf("scan planning visit: %w", err)
		}
		if starts.Valid {
			v.StartsAt = starts.String
		}
		if startsFull.Valid {
			v.StartsAtFull = startsFull.String
		}
		v.Cancelled = int(cancelled)
		v.Arrived = int(arrived)
		v.DoctorName = DoctorDisplayName(nom.String, prenom.String, patronyme.String)
		v.ExamWebName = strings.TrimSpace(examWeb.String)
		v.ExamName = strings.TrimSpace(exam.String)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// PlanningVisitState maps Medialog flags to a patient-facing state.
// startsAtFull is DATE_START with seconds, compared to the same Moscow now
// that the SQL window sends as CONVERT(datetime, @now, 126).
// warned_absent is "Пациент не придёт", not a no-show verdict.
func PlanningVisitState(cancelled, arrived int, startsAtFull string, now time.Time, waitlist bool) string {
	if cancelled != 0 {
		return "warned_absent"
	}
	if arrived != 0 {
		return "attended"
	}
	nowWall := now.In(moscowLocation()).Format("2006-01-02 15:04:05")
	if startsAtFull >= nowWall {
		if waitlist {
			return "waitlist"
		}
		return "scheduled"
	}
	return "not_marked"
}

// PlanningBranch resolves a human name and address. Unknown ids keep the Medialog code.
func PlanningBranch(id int, code string) (name string, address *string, ok bool) {
	code = strings.TrimSpace(code)
	if id == 0 && code == "" {
		return "", nil, false
	}
	if b, found := BranchByID(id); found {
		addr := b.Address
		return b.Name, &addr, true
	}
	return code, nil, true
}
