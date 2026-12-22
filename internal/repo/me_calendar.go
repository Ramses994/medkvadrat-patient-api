package repo

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"sync"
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

func historyYearsSQL() string {
	return `
SELECT DISTINCT y FROM (
  SELECT YEAR(` + visitCalendarDayExpr + `) AS y
  FROM PLANNING p
  LEFT JOIN PL_SUBJ ps ON ps.PL_SUBJ_ID = p.PL_SUBJ_ID
  LEFT JOIN PL_EXAM ex ON ex.PL_EXAM_ID = p.PL_EXAM_ID
  WHERE p.PATIENTS_ID = @pid` + planningHistoryVisibilitySQL() + `
    AND ` + visitCalendarDayExpr + ` IS NOT NULL
  UNION
  SELECT YEAR(m.DATE_CONSULTATION) AS y
  FROM MOTCONSU m
  LEFT JOIN MODELS md ON md.Models_ID = m.MODELS_ID
  WHERE m.PATIENTS_ID = @pid
    AND ISNULL(m.REC_STATUS,'') NOT IN ('D', 'X')
    AND m.DATE_CONSULTATION IS NOT NULL
` + chartPublicationSQL + labModelExcludeSQL() + `
  UNION
  SELECT YEAR(COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE)) AS y
  FROM dbo.IMAGES im
  WHERE im.PATIENTS_ID = @pid
    AND ISNULL(im.PUBLISHED, 0) = 1
    AND COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) IS NOT NULL
  UNION
  SELECT YEAR(r.KRN_CREATE_DATE) AS y
  FROM LAB_ANT_RESULTS r
  WHERE r.PATIENTS_ID = @pid
    AND r.KRN_CREATE_DATE IS NOT NULL
) years
WHERE y IS NOT NULL`
}

func (r *MeRepo) HistoryYears(ctx context.Context, patientID int64) ([]int, error) {
	seen := map[int]struct{}{}
	if err := scanYears(ctx, r.db, historyYearsSQL(), patientID, seen); err != nil {
		return nil, err
	}
	return yearsDesc(seen), nil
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
	toExclusive := from.AddDate(0, 1, 0)
	to := toExclusive.AddDate(0, 0, -1)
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

	var (
		appts   []PlanningVisit
		visits  []PlanningVisit
		labs    []string
		studies []Study
		mu      sync.Mutex
		wg      sync.WaitGroup
		errOnce sync.Once
		first   error
	)
	fail := func(err error) {
		if err != nil {
			errOnce.Do(func() { first = err })
		}
	}
	sem := make(chan struct{}, 3)
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fail(fn())
		}()
	}
	run(func() error {
		rows, err := r.PlanningAppointments(ctx, patientID, time.Now(), "upcoming")
		if err != nil {
			return err
		}
		mu.Lock()
		appts = rows
		mu.Unlock()
		return nil
	})
	run(func() error {
		rows, err := r.PlanningVisits(ctx, patientID, from, to)
		if err != nil {
			return err
		}
		mu.Lock()
		visits = rows
		mu.Unlock()
		return nil
	})
	run(func() error {
		rows, err := r.labDays(ctx, patientID, from, toExclusive)
		if err != nil {
			return err
		}
		mu.Lock()
		labs = rows
		mu.Unlock()
		return nil
	})
	run(func() error {
		rows, err := r.StudiesByPatientRange(ctx, patientID, from, toExclusive)
		if err != nil {
			return err
		}
		mu.Lock()
		studies = rows
		mu.Unlock()
		return nil
	})
	wg.Wait()
	if first != nil {
		return nil, first
	}
	for _, v := range appts {
		d := dayOfStamp(v.StartsAt)
		if inRange(d, from, to) {
			add(d, "appointment")
		}
	}
	for _, v := range visits {
		add(dayOfStamp(v.StartsAt), "visit")
	}
	for _, d := range labs {
		add(d, "analysis")
	}
	for _, s := range studies {
		if s.StudyDate == nil {
			continue
		}
		d := s.StudyDate.UTC().Format("2006-01-02")
		if d >= from.Format("2006-01-02") && d < toExclusive.Format("2006-01-02") {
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
	next := day.AddDate(0, 0, 1)
	visits, err := r.PlanningVisits(ctx, patientID, day, day)
	if err != nil {
		return out, err
	}
	out.Visits = visits
	studies, err := r.StudiesByPatientRange(ctx, patientID, day, next)
	if err != nil {
		return out, err
	}
	out.Studies = studies
	panels, err := r.labPanelsOnDay(ctx, patientID, day, next)
	if err != nil {
		return out, err
	}
	out.Analyses = panels
	return out, nil
}

func (r *MeRepo) labPanelsOnDay(ctx context.Context, patientID int64, from, toExclusive time.Time) ([]LabPanel, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
  r.LAB_ANT_RESULTS_ID,
  ISNULL(r.PATDIREC_ID,0),
  ISNULL(LEFT(CAST(p.DESCRIPTION AS varchar(500)), 250),''),
  p.CREATE_DATE_TIME,
  ISNULL(r.GROUP_NAME,''),
  ISNULL(r.CODE,''),
  ISNULL(r.NAME,''),
  ISNULL(r.VALUE,''),
  ISNULL(r.UNIT_NAME,''),
  ISNULL(r.NORMS,''),
  ISNULL(r.METHOD_NAME,''),
  ISNULL(r.APPROVING_DOCTOR,''),
  r.KRN_CREATE_DATE,
  ISNULL(CAST(r.TEST_COMMENT AS varchar(4000)),'')
FROM LAB_ANT_RESULTS r
LEFT JOIN PATDIREC p ON p.PATDIREC_ID = r.PATDIREC_ID AND p.PATIENTS_ID = r.PATIENTS_ID
WHERE r.PATIENTS_ID = @pid
  AND r.KRN_CREATE_DATE >= CONVERT(datetime, @from, 23)
  AND r.KRN_CREATE_DATE < CONVERT(datetime, @to, 23)
ORDER BY r.PATDIREC_ID DESC, r.GROUP_NAME, r.NAME`,
		sql.Named("pid", patientID),
		sql.Named("from", from.Format("2006-01-02")),
		sql.Named("to", toExclusive.Format("2006-01-02")),
	)
	if err != nil {
		return nil, fmt.Errorf("calendar lab panels: %w", err)
	}
	defer rows.Close()
	var raw []LabPanelRow
	for rows.Next() {
		var row LabPanelRow
		var orderedAt sql.NullTime
		if err := rows.Scan(
			&row.ResultID, &row.PatdirecID, &row.PanelName, &orderedAt,
			&row.GroupName, &row.Code, &row.Name, &row.Value, &row.Unit, &row.Norms,
			&row.Method, &row.ApprovedBy, &row.ReadyAt, &row.TestComment,
		); err != nil {
			return nil, fmt.Errorf("calendar lab panels: %w", err)
		}
		if orderedAt.Valid {
			t := orderedAt.Time
			row.OrderedAt = &t
		}
		raw = append(raw, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("calendar lab panels: %w", err)
	}
	panels := BuildLabPanels(raw)
	if panels == nil {
		return []LabPanel{}, nil
	}
	return panels, nil
}

func (r *MeRepo) labDays(ctx context.Context, patientID int64, from, toExclusive time.Time) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT DISTINCT CONVERT(varchar(10), r.KRN_CREATE_DATE, 23)
FROM LAB_ANT_RESULTS r
WHERE r.PATIENTS_ID = @pid
  AND r.KRN_CREATE_DATE >= CONVERT(datetime, @from, 23)
  AND r.KRN_CREATE_DATE < CONVERT(datetime, @to, 23)`,
		sql.Named("pid", patientID),
		sql.Named("from", from.Format("2006-01-02")),
		sql.Named("to", toExclusive.Format("2006-01-02")),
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
