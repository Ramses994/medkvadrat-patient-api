package repo

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Dashboard branch FM_ORG_IDs (fixed display order: Каширка, Куркино, Куркино 2).
var DashboardBranchOrder = []int{106, 3, 496}

// DashboardPlanningRow is one appointment from Medialog for the dashboard.
type DashboardPlanningRow struct {
	PlanningID   int64
	PatientID    int64
	PatientPhone string
	PatientName  string
	DoctorID     int64
	DoctorName   string
	ApptVersion  string
	BranchID     int
	BranchCode   string
	Time         string // HH:MM wall-clock
	Status       int
	IsWaitlist   bool
}

func dashboardScheduleSQL(waitlistIDs []int64) (string, []any) {
	examSQL, examArgs := examSelectSQL(waitlistIDs)
	q := `
SELECT
  p.PLANNING_ID,
  p.PATIENTS_ID,
  COALESCE(NULLIF(LTRIM(RTRIM(pt.MOBIL_TELEFON)),''), NULLIF(LTRIM(RTRIM(pt.TEL)),''), NULLIF(LTRIM(RTRIM(pt.RAB_TEL)),''), '') AS PHONE,
` + patientNamePartsExprs("pt") + `,
  ISNULL(ps.MEDECINS_ID, 0) AS DOCTOR_ID,
` + doctorNamePartsExprs("ps") + `,
` + examSQL + `,
  o.FM_ORG_ID AS BRANCH_ID,
  ISNULL(o.CODE,'') AS BRANCH_CODE,
  CONVERT(varchar(5), DATEADD(MINUTE,(p.HEURE/100)*60+(p.HEURE%100), p.DATE_CONS), 108) AS TIME_HHMM,
  CAST(ISNULL(p.STATUS,-1) AS int) AS STATUS,
  ISNULL(p.PL_SUBJ_ID, 0) AS PL_SUBJ_ID,
  ISNULL(p.PL_EXAM_ID, 0) AS PL_EXAM_ID,
  CONVERT(varchar(19), p.DATE_START, 120) AS DATE_START_FULL
FROM PLANNING p
JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
JOIN FM_ORG o ON o.FM_ORG_ID = ps.FM_INTORG_ID
JOIN PATIENTS pt ON pt.PATIENTS_ID = p.PATIENTS_ID
LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
WHERE p.PATIENTS_ID IS NOT NULL
  AND ISNULL(p.CANCELLED,0) = 0
  AND ISNULL(p.STATUS,0) = 0
  AND ps.FM_INTORG_ID IN (106, 3, 496)
  AND p.DATE_CONS = CAST(@date AS date)
ORDER BY o.FM_ORG_ID, TIME_HHMM`
	return q, examArgs
}

// DashboardPlanningRows loads appointments for one calendar day across three branches.
func DashboardPlanningRows(ctx context.Context, db *sql.DB, date time.Time, waitlistIDs []int64) ([]DashboardPlanningRow, error) {
	dateBound := date.Format("2006-01-02")
	q, examArgs := dashboardScheduleSQL(waitlistIDs)
	args := append([]any{sql.Named("date", dateBound)}, examArgs...)

	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query dashboard schedule: %w", err)
	}
	defer rows.Close()

	var out []DashboardPlanningRow
	for rows.Next() {
		var r DashboardPlanningRow
		var timeRaw, dateStart, webName, examName, phone string
		var pNom, pPrenom, pPatronym, dNom, dPrenom, dPatronym string
		var isWaitlist, status bitInt
		var plSubj, plExam, doctorID int64
		var patientID sql.NullInt64
		if err := rows.Scan(
			&r.PlanningID,
			&patientID,
			&phone,
			&pNom, &pPrenom, &pPatronym,
			&doctorID,
			&dNom, &dPrenom, &dPatronym,
			&webName,
			&examName,
			&isWaitlist,
			&r.BranchID,
			&r.BranchCode,
			&timeRaw,
			&status,
			&plSubj,
			&plExam,
			&dateStart,
		); err != nil {
			return nil, fmt.Errorf("scan dashboard schedule: %w", err)
		}
		_ = webName
		_ = examName
		r.IsWaitlist = isWaitlist != 0
		r.Status = int(status)
		r.Time = normalizeHHMM(timeRaw)
		if patientID.Valid && patientID.Int64 > 0 {
			r.PatientID = patientID.Int64
		}
		r.PatientPhone = strings.TrimSpace(phone)
		r.PatientName = PatientDisplayName(pNom, pPrenom, pPatronym)
		if doctorID > 0 {
			r.DoctorID = doctorID
		}
		r.DoctorName = DoctorDisplayName(dNom, dPrenom, dPatronym)
		r.ApptVersion = ApptVersion(dateStart, plSubj, plExam)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows dashboard schedule: %w", err)
	}
	return out, nil
}

func normalizeHHMM(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 5 {
		return s[:5]
	}
	return s
}

func otherAppointments(self DashboardPlanningRow, siblings []DashboardPlanningRow) []OtherAppointment {
	out := make([]OtherAppointment, 0)
	if self.PatientID <= 0 {
		return out
	}
	for _, sib := range siblings {
		if sib.PlanningID == self.PlanningID || sib.PatientID != self.PatientID {
			continue
		}
		out = append(out, OtherAppointment{
			PlanningID: sib.PlanningID,
			Time:       sib.Time,
			DoctorID:   sib.DoctorID,
			DoctorName: sib.DoctorName,
			BranchID:   sib.BranchID,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		return out[i].PlanningID < out[j].PlanningID
	})
	return out
}

// OtherAppointment is another same-day visit of the same patient.
type OtherAppointment struct {
	PlanningID int64
	Time       string
	DoctorID   int64
	DoctorName string
	BranchID   int
}

// DashboardCallMark is a registry call overlay. It does not change MAX confirmation.
type DashboardCallMark struct {
	Mark      string
	NoteCode  string
	Version   int
	UpdatedBy string
	UpdatedAt string
}

// DashboardAppointment is one slot in the dashboard response (before JSON DTO).
type DashboardAppointment struct {
	PlanningID        int64
	PatientID         int64
	PatientPhone      string
	PatientName       string
	DoctorID          int64
	DoctorName        string
	Time              string
	Status            int
	Confirmation      *string
	ConfirmationHint  string
	IsWaitlist        bool
	OnWaitlist        bool
	OtherAppointments []OtherAppointment
	CallMark          *DashboardCallMark
}

type ConfirmationOverlay struct {
	Status  string
	Version string
}

const ConfirmationUnknownVersionHint = "ответ получен ранее (время могло измениться)"

// DashboardBranchSchedule groups appointments for a branch.
type DashboardBranchSchedule struct {
	BranchID     int
	BranchCode   string
	Name         string
	Appointments []DashboardAppointment
}

// DashboardSchedule is the full day schedule for three branches.
type DashboardSchedule struct {
	Date     string
	Branches []DashboardBranchSchedule
}

// BuildDashboardSchedule groups rows by branch in fixed order and merges confirmation overlay.
func BuildDashboardSchedule(date time.Time, rows []DashboardPlanningRow, confirmations map[int64]ConfirmationOverlay) DashboardSchedule {
	byBranch := make(map[int][]DashboardPlanningRow)
	byPatient := make(map[int64][]DashboardPlanningRow)
	for _, row := range rows {
		byBranch[row.BranchID] = append(byBranch[row.BranchID], row)
		if row.PatientID > 0 {
			byPatient[row.PatientID] = append(byPatient[row.PatientID], row)
		}
	}

	branches := make([]DashboardBranchSchedule, 0, len(DashboardBranchOrder))
	for _, branchID := range DashboardBranchOrder {
		b := DashboardBranchSchedule{
			BranchID:     branchID,
			Appointments: []DashboardAppointment{},
		}
		if br, ok := BranchByID(branchID); ok {
			b.Name = br.Name
		}
		for _, row := range byBranch[branchID] {
			if b.BranchCode == "" {
				b.BranchCode = row.BranchCode
			}
			appt := DashboardAppointment{
				PlanningID:        row.PlanningID,
				PatientID:         row.PatientID,
				PatientPhone:      row.PatientPhone,
				PatientName:       strings.TrimSpace(row.PatientName),
				DoctorID:          row.DoctorID,
				DoctorName:        row.DoctorName,
				Time:              row.Time,
				Status:            row.Status,
				IsWaitlist:        row.IsWaitlist,
				OtherAppointments: otherAppointments(row, byPatient[row.PatientID]),
			}
			if o, ok := confirmations[row.PlanningID]; ok && o.Status != "" {
				if o.Version == "" || row.ApptVersion == "" || o.Version != row.ApptVersion {
					appt.ConfirmationHint = ConfirmationUnknownVersionHint
				} else {
					s := o.Status
					appt.Confirmation = &s
				}
			}
			b.Appointments = append(b.Appointments, appt)
		}
		branches = append(branches, b)
	}

	return DashboardSchedule{
		Date:     date.Format("2006-01-02"),
		Branches: branches,
	}
}

// DashboardConfirmationCounts counts confirmation statuses, skipping waitlist rows.
func DashboardConfirmationCounts(branches []DashboardBranchSchedule) map[string]int {
	counts := map[string]int{"confirmed": 0, "declined": 0, "reschedule": 0, "pending": 0}
	for _, b := range branches {
		for _, a := range b.Appointments {
			if a.IsWaitlist || (a.Confirmation == nil && a.ConfirmationHint != "") {
				continue
			}
			key := "pending"
			if a.Confirmation != nil && *a.Confirmation != "" {
				key = *a.Confirmation
			}
			counts[key]++
		}
	}
	return counts
}
