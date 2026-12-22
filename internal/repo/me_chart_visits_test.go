package repo

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func chartVisitCols() []string {
	return []string{
		"MOTCONSU_ID", "STARTS_AT", "STARTS_AT_FULL", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "EXAM_NAME", "PLANNING_ID",
		"MODELS_ID", "REC_STATUS", "PUBLISHED", "AUTO_PUBLIC",
	}
}

func TestPlanningVisits_IncludesUnlinkedChartWhenHistoryEmpty(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	planCols := []string{
		"PLANNING_ID", "STARTS_AT", "STARTS_AT_FULL", "DURATION_MIN", "CANCELLED", "ARRIVED",
		"BRANCH_ID", "BRANCH_CODE", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "PL_SUBJ_ID", "PL_EXAM_ID", "EXAM_WEB_NAME", "EXAM_NAME",
	}
	mock.ExpectQuery(`(?s)FROM PLANNING p[\s\S]*PATIENT_ARRIVEE`).
		WillReturnRows(sqlmock.NewRows(planCols))

	chartCols := chartVisitCols()
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).
		WillReturnRows(sqlmock.NewRows(chartCols).
			AddRow(int64(501), "2026-10-13 10:00", "2026-10-13 10:00:00", int64(9), "Врач", "Имя", "", "Осмотр", nil, int64(3), "A", int64(1), int64(0)).
			AddRow(int64(502), "2026-10-13 11:00", "2026-10-13 11:00:00", int64(9), "Врач", "Имя", "", "Осмотр", int64(0), int64(3), "W", int64(0), int64(1)))

	r := &MeRepo{db: db}
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	got, err := r.PlanningVisits(context.Background(), 22, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("second profile chart visits missing: n=%d", len(got))
	}
	ids := map[int64]bool{got[0].MotconsuID: true, got[1].MotconsuID: true}
	if !ids[501] || !ids[502] {
		t.Fatalf("chart ids: %+v", got)
	}
	if got[0].PlanningID != 0 || got[1].PlanningID != 0 {
		t.Fatalf("unlinked charts must not invent planning ids: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPlanningVisits_SkipsChartAlreadyLinkedToVisiblePlanning(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	planCols := []string{
		"PLANNING_ID", "STARTS_AT", "STARTS_AT_FULL", "DURATION_MIN", "CANCELLED", "ARRIVED",
		"BRANCH_ID", "BRANCH_CODE", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "PL_SUBJ_ID", "PL_EXAM_ID", "EXAM_WEB_NAME", "EXAM_NAME",
	}
	mock.ExpectQuery(`(?s)FROM PLANNING p[\s\S]*PATIENT_ARRIVEE`).
		WillReturnRows(sqlmock.NewRows(planCols).
			AddRow(int64(10), "2026-10-13 10:00", "2026-10-13 10:00:00", 30, int64(0), int64(1),
				int64(106), "К", int64(1), "П", "П", "", int64(1), int64(2), "", "Терапия"))

	chartCols := chartVisitCols()
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).
		WillReturnRows(sqlmock.NewRows(chartCols).
			AddRow(int64(501), "2026-10-13 10:00", "2026-10-13 10:00:00", int64(1), "П", "П", "", "Терапия", int64(10), int64(3), "A", int64(1), int64(0)))

	r := &MeRepo{db: db}
	from := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	to := from
	got, err := r.PlanningVisits(context.Background(), 11, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PlanningID != 10 || got[0].MotconsuID != 501 {
		t.Fatalf("linked chart must stay on the planning visit: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryYears_IncludesChartYear(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectQuery(`(?s)UNION`).
		WillReturnRows(sqlmock.NewRows([]string{"y"}).AddRow(int64(2026)))

	r := &MeRepo{db: db}
	years, err := r.HistoryYears(context.Background(), 22)
	if err != nil {
		t.Fatal(err)
	}
	if len(years) != 1 || years[0] != 2026 {
		t.Fatalf("chart year missing: %v", years)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCalendarMonth_IncludesChartVisitDay(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.MatchExpectationsInOrder(false)
	planCols := []string{
		"PLANNING_ID", "STARTS_AT", "STARTS_AT_FULL", "DURATION_MIN", "CANCELLED", "ARRIVED",
		"BRANCH_ID", "BRANCH_CODE", "MEDECINS_ID", "NOM", "PRENOM", "PATRONYME", "PL_SUBJ_ID", "PL_EXAM_ID", "EXAM_WEB_NAME", "EXAM_NAME",
	}
	mock.ExpectQuery(`(?s)FROM PLANNING p[\s\S]*DATE_START >=`).
		WillReturnRows(sqlmock.NewRows(planCols))
	mock.ExpectQuery(`(?s)FROM PLANNING p[\s\S]*PATIENT_ARRIVEE`).
		WillReturnRows(sqlmock.NewRows(planCols))
	chartCols := chartVisitCols()
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).
		WillReturnRows(sqlmock.NewRows(chartCols).
			AddRow(int64(501), "2026-10-13 10:00", "2026-10-13 10:00:00", int64(9), "Врач", "Имя", "", "Осмотр", nil, int64(3), "A", int64(1), int64(0)))
	mock.ExpectQuery(`(?s)FROM LAB_ANT_RESULTS`).
		WillReturnRows(sqlmock.NewRows([]string{"d"}))
	prev := loadStudySQL
	loadStudySQL = func(context.Context, *sql.DB) (studySQL, error) {
		return studySQL{list: studyListSQLFile, mode: studyModeFile}, nil
	}
	t.Cleanup(func() { loadStudySQL = prev })
	mock.ExpectQuery(`(?s)FROM dbo.IMAGES`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "ext", "disk", "consult", "created", "folder"}))

	r := &MeRepo{db: db}
	days, err := r.CalendarMonth(context.Background(), 22, 2026, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range days {
		if d.Date == "2026-10-13" && d.Count > 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("calendar missing chart day: %+v", days)
	}
}
