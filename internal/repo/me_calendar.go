package repo

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"
)

// CalendarDay is a compact month-grid cell: date plus event kinds, no EMR text.
type CalendarDay struct {
	Date  string
	Types []string
	Count int
}

// CalendarDateDetail is the day drill-down without PDF bytes or full protocol text.
type CalendarDateDetail struct {
	Date         string
	Appointments []PlanningVisit
	Visits       []PlanningVisit
	Analyses     []LabPanel
	Studies      []Study
}

func (r *MeRepo) HistoryYears(ctx context.Context, patientID int64) ([]int, error) {
	seen := map[int]struct{}{}
	if err := r.collectVisitYears(ctx, patientID, seen); err != nil {
		return nil, err
	}
	if err := r.collectChartYears(ctx, patientID, seen); err != nil {
		return nil, err
	}
	if err := r.collectStudyYears(ctx, patientID, seen); err != nil {
		return nil, err
	}
	if err := r.collectLabYears(ctx, patientID, seen); err != nil {
		return nil, err
	}
	return yearsDesc(seen), nil
}

func (r *MeRepo) collectVisitYears(ctx context.Context, patientID int64, seen map[int]struct{}) error {
	q := `
SELECT DISTINCT YEAR(` + visitCalendarDayExpr + `)
FROM PLANNING p
LEFT JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
WHERE p.PATIENTS_ID = @pid` + planningHistoryVisibilitySQL() + `
  AND ` + visitCalendarDayExpr + ` IS NOT NULL`
	return scanYears(ctx, r.db, q, patientID, seen)
}

func (r *MeRepo) collectChartYears(ctx context.Context, patientID int64, seen map[int]struct{}) error {
	q := `
SELECT DISTINCT YEAR(m.DATE_CONSULTATION)
FROM MOTCONSU m
WHERE m.PATIENTS_ID = @pid
  AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')
  AND m.DATE_CONSULTATION IS NOT NULL`
	return scanYears(ctx, r.db, q, patientID, seen)
}

func (r *MeRepo) collectStudyYears(ctx context.Context, patientID int64, seen map[int]struct{}) error {
	q := `
SELECT DISTINCT YEAR(COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE))
FROM dbo.IMAGES im
WHERE im.PATIENTS_ID = @pid
  AND ISNULL(im.PUBLISHED, 0) = 1
  AND COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) IS NOT NULL`
	return scanYears(ctx, r.db, q, patientID, seen)
}

func (r *MeRepo) collectLabYears(ctx context.Context, patientID int64, seen map[int]struct{}) error {
	q := `
SELECT DISTINCT YEAR(r.KRN_CREATE_DATE)
FROM LAB_ANT_RESULTS r
WHERE r.PATIENTS_ID = @pid
  AND r.KRN_CREATE_DATE IS NOT NULL`
	return scanYears(ctx, r.db, q, patientID, seen)
}

func scanYears(ctx context.Context, db *sql.DB, q string, patientID int64, seen map[int]struct{}) error {
	rows, err := db.QueryContext(ctx, q, sql.Named("pid", patientID))
	if err != nil {
		return fmt.Errorf("history years: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var y sql.NullInt64
		if err := rows.Scan(&y); err != nil {
			return fmt.Errorf("history years: %w", err)
		}
		if y.Valid && y.Int64 >= 1900 && y.Int64 <= 2100 {
			seen[int(y.Int64)] = struct{}{}
		}
	}
	return rows.Err()
}

func yearsDesc(seen map[int]struct{}) []int {
	out := make([]int, 0, len(seen))
	for y := range seen {
		out = append(out, y)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out
}

func (r *MeRepo) CalendarMonth(ctx context.Context, patientID int64, year, month int) ([]CalendarDay, error) {
	from := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, -1)
	buckets := map[string]map[string]int{}
	add := func(day, kind string) {
		if day == "" {
			return
		}
		if buckets[day] == nil {
			buckets[day] = map[string]int{}
		}
		buckets[day][kind]++
	}

	appts, err := r.PlanningAppointments(ctx, patientID, time.Now(), "upcoming")
	if err != nil {
		return nil, err
	}
	for _, v := range appts {
		d := dayOfStamp(v.StartsAt)
		if inRange(d, from, to) {
			add(d, "appointment")
		}
	}
	visits, err := r.PlanningVisits(ctx, patientID, from, to)
	if err != nil {
		return nil, err
	}
	for _, v := range visits {
		add(dayOfStamp(v.StartsAt), "visit")
	}
	labs, err := r.labDays(ctx, patientID, from, to)
	if err != nil {
		return nil, err
	}
	for _, d := range labs {
		add(d, "analysis")
	}
	studies, err := r.StudiesByPatient(ctx, patientID)
	if err != nil {
		return nil, err
	}
	for _, s := range studies {
		if s.StudyDate == nil {
			continue
		}
		d := s.StudyDate.UTC().Format("2006-01-02")
		if inRange(d, from, to) {
			add(d, "study")
		}
	}

	out := make([]CalendarDay, 0, len(buckets))
	for day, kinds := range buckets {
		types := make([]string, 0, 4)
		count := 0
		for _, k := range []string{"appointment", "visit", "analysis", "study"} {
			if n := kinds[k]; n > 0 {
				types = append(types, k)
				count += n
			}
		}
		out = append(out, CalendarDay{Date: day, Types: types, Count: count})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

func (r *MeRepo) CalendarDate(ctx context.Context, patientID int64, day time.Time) (CalendarDateDetail, error) {
	key := day.Format("2006-01-02")
	out := CalendarDateDetail{Date: key, Appointments: []PlanningVisit{}, Visits: []PlanningVisit{}, Analyses: []LabPanel{}, Studies: []Study{}}
	appts, err := r.PlanningAppointments(ctx, patientID, time.Now(), "upcoming")
	if err != nil {
		return out, err
	}
	for _, v := range appts {
		if dayOfStamp(v.StartsAt) == key {
			out.Appointments = append(out.Appointments, v)
		}
	}
	visits, err := r.PlanningVisits(ctx, patientID, day, day)
	if err != nil {
		return out, err
	}
	out.Visits = visits
	studies, err := r.StudiesByPatient(ctx, patientID)
	if err != nil {
		return out, err
	}
	for _, s := range studies {
		if s.StudyDate != nil && s.StudyDate.UTC().Format("2006-01-02") == key {
			out.Studies = append(out.Studies, s)
		}
	}
	return out, nil
}

func (r *MeRepo) labDays(ctx context.Context, patientID int64, from, to time.Time) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT DISTINCT CONVERT(varchar(10), r.KRN_CREATE_DATE, 23)
FROM LAB_ANT_RESULTS r
WHERE r.PATIENTS_ID = @pid
  AND CAST(r.KRN_CREATE_DATE AS date) >= CONVERT(date, @from, 23)
  AND CAST(r.KRN_CREATE_DATE AS date) <= CONVERT(date, @to, 23)`,
		sql.Named("pid", patientID),
		sql.Named("from", from.Format("2006-01-02")),
		sql.Named("to", to.Format("2006-01-02")),
	)
	if err != nil {
		return nil, fmt.Errorf("calendar labs: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d sql.NullString
		if err := rows.Scan(&d); err != nil {
			return nil, fmt.Errorf("calendar labs: %w", err)
		}
		if d.Valid {
			out = append(out, d.String)
		}
	}
	return out, rows.Err()
}

func dayOfStamp(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return ""
}

func inRange(day string, from, to time.Time) bool {
	if day == "" {
		return false
	}
	return day >= from.Format("2006-01-02") && day <= to.Format("2006-01-02")
}
