package repo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func init() {
	loadChartExtra = func(context.Context, *sql.DB, int64, int64) (chartExtra, error) {
		return chartExtra{}, nil
	}
}

func TestVisitResultByPlanningID_OwnerMismatch(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	_, err = r.VisitResultByPlanningID(context.Background(), 10, 99)
	if !errors.Is(err, ErrVisitNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestVisitResultByPlanningID_NoProtocol(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "Каширка", "Иванов", "Иван", "", "Терапия", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanningID != 55 || got.HasProtocol || got.SummaryText != "" || !got.Arrived {
		t.Fatalf("%+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResultSQL_TimeFallbackIsUnlinkedOnly(t *testing.T) {
	src, err := os.ReadFile("me_visit_result.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	if !strings.Contains(body, "m.PLANNING_ID = @id") {
		t.Fatal("expected strict PLANNING_ID bind")
	}
	if !strings.Contains(body, "m.PLANNING_ID IS NULL") || !strings.Contains(body, "m.PLANNING_ID = 0") {
		t.Fatal("time fallback must treat NULL and 0 as an empty PLANNING_ID")
	}
	if !strings.Contains(body, "DATEADD(minute, -10") || !strings.Contains(body, "m.DATE_CONSULTATION < DATEADD(minute, 10") {
		t.Fatal("time fallback must be [start-10min, start+10min)")
	}
	if !strings.Contains(body, "TRY_CONVERT(datetime, CASE WHEN LEN(@start) = 16 THEN @start + ':00' ELSE @start END, 120)") {
		t.Fatal("minute-precision booking time must convert with style 120, including :30")
	}
	if !strings.Contains(body, "(p.HEURE / 100) * 60 + (p.HEURE % 100)") {
		t.Fatal("half-hour slots must also match the HEURE wall clock")
	}
	if strings.Contains(body, "ISTORIQ_ZHIZNI") || strings.Contains(body, "ANAMNEZ_ZHIZNI") {
		t.Fatal("MOTCONSU has no ZHIZN column")
	}
	if !strings.Contains(body, "OBHIJ_ANAMNEZ") || !strings.Contains(body, "EPIDANAMNEZ") || !strings.Contains(body, "MANIPULQCII") {
		t.Fatal("confirmed anamnesis columns must be checked before they are read")
	}
	if !strings.Contains(body, "ps.MEDECINS_ID = m.MEDECINS_ID") || !strings.Contains(body, "p.DATE_START <= DATEADD(minute, 10, m.DATE_CONSULTATION)") {
		t.Fatal("fallback must refuse a chart that also matches another same-doctor booking")
	}
	if !strings.Contains(body, "SELECT TOP 2") {
		t.Fatal("fallback must still detect an ambiguous match")
	}
}

func TestVisitResultByPlanningID_WithTexts(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "Петров", "П", "", "Приём", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", "Жалоба", "", "Осмотр ок", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnRows(sqlmock.NewRows([]string{"DIAGNOZ", "KOMMENTARIJ", "ITOG"}).AddRow(
		driver.Value(nil), driver.Value(nil), "Итог",
	))
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnRows(sqlmock.NewRows([]string{
		"REKOMENDACII", "NAZNAHENIQ", "PLAN", "YAVKA",
	}).AddRow("Пить воду", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || got.ProtocolLabel != "Приём завершён" {
		t.Fatalf("%+v", got)
	}
	for _, need := range []string{"Жалоба", "Осмотр ок", "Итог", "Пить воду"} {
		if !strings.Contains(got.SummaryText, need) {
			t.Fatalf("summary missing %q: %q", need, got.SummaryText)
		}
	}
	keys := map[string]string{}
	for _, section := range got.Sections {
		keys[section.Key] = section.Text
		if strings.TrimSpace(section.Title) == "" || strings.TrimSpace(section.Text) == "" {
			t.Fatalf("empty section %+v", section)
		}
	}
	if keys["complaints"] != "Жалоба" || keys["exam"] != "Осмотр ок" {
		t.Fatalf("sections %+v", got.Sections)
	}
	if !strings.Contains(keys["diagnosis"], "Итог") || keys["recommendations"] != "Пить воду" {
		t.Fatalf("sections %+v", got.Sections)
	}
	if _, ok := keys["history"]; ok {
		t.Fatal("empty history must be omitted")
	}
}

func TestVisitResultByPlanningID_Data22Error(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", "t", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(errors.New("driver boom"))
	r := &MeRepo{db: db}
	_, err = r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err == nil || !strings.Contains(err.Error(), "data22") {
		t.Fatalf("want data22 error, got %v", err)
	}
}

func TestVisitResultByPlanningID_Data24Error(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", "t", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(errors.New("driver boom"))
	r := &MeRepo{db: db}
	_, err = r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err == nil || !strings.Contains(err.Error(), "data24") {
		t.Fatalf("want data24 error, got %v", err)
	}
}

func TestVisitResultByPlanningID_AmbiguousMotconsuEmpty(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(1), "A", "C", "older", "", "", "").
		AddRow(int64(2), "A", "C", "newer", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" || got.ProtocolLabel != "" || got.PlanningID != 55 || len(got.Sections) != 0 {
		t.Fatalf("ambiguous motconsu must not pick a protocol: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResultByPlanningID_SingleMotconsu(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(42), "A", "C", "only", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "only") {
		t.Fatalf("%+v", got)
	}
}

func TestVisitResultByPlanningID_Data22NoRowsOK(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "Жалоба") {
		t.Fatalf("%+v", got)
	}
}

func TestVisitResultByPlanningID_UnlinkedWithinMinutes(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
		sql.Named("start", "2026-06-01 10:00"),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "Жалоба без связи", "", "", ""))
	mock.ExpectQuery(`(?s)ps\.MEDECINS_ID = m\.MEDECINS_ID`).WillReturnRows(sqlmock.NewRows([]string{"PLANNING_ID"}).AddRow(int64(55)))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "Жалоба без связи") {
		t.Fatalf("%+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResultByPlanningID_UnlinkedAmbiguous(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
		sql.Named("start", "2026-06-01 10:00"),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(1), "A", "C", "one", "", "", "").AddRow(int64(2), "A", "C", "two", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" {
		t.Fatalf("ambiguous unlinked charts must not be shown: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResultByPlanningID_CompetingBookings(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
		sql.Named("start", "2026-06-01 10:00"),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "shared", "", "", ""))
	mock.ExpectQuery(`(?s)ps\.MEDECINS_ID = m\.MEDECINS_ID`).WillReturnRows(sqlmock.NewRows([]string{"PLANNING_ID"}).
		AddRow(int64(55)).AddRow(int64(56)))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" || len(got.Sections) != 0 {
		t.Fatalf("one chart matching two bookings must stay empty: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestConsultationInPlanningWindow_Boundary(t *testing.T) {
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if !consultationInPlanningWindow(start, start.Add(-10*time.Minute)) {
		t.Fatal("ten minutes before the booking is inside the window")
	}
	if consultationInPlanningWindow(start, start.Add(-10*time.Minute-time.Second)) {
		t.Fatal("earlier than ten minutes is outside")
	}
	if !consultationInPlanningWindow(start, start.Add(10*time.Minute-time.Second)) {
		t.Fatal("just before ten minutes after the booking is inside")
	}
	if consultationInPlanningWindow(start, start.Add(10*time.Minute)) {
		t.Fatal("exactly ten minutes after the booking is outside")
	}
}

func TestVisitResult_AnamnesisSchemaError(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() {
		loadChartExtra = prev
		extraColMu.Lock()
		extraColReady = false
		extraColNames = nil
		extraColMu.Unlock()
	})
	extraColMu.Lock()
	extraColReady = false
	extraColNames = nil
	extraColMu.Unlock()

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)TABLE_NAME = 'MOTCONSU'`).WillReturnError(errors.New("schema down"))
	r := &MeRepo{db: db}
	_, err = r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err == nil || !errors.Is(err, ErrVisitSchema) || !strings.Contains(err.Error(), "visit anamnesis") {
		t.Fatalf("schema error must fail the visit, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResult_AnamnesisColumnAbsent(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() {
		loadChartExtra = prev
		extraColMu.Lock()
		extraColReady = false
		extraColNames = nil
		extraColMu.Unlock()
	})
	extraColMu.Lock()
	extraColReady = false
	extraColNames = nil
	extraColMu.Unlock()

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)TABLE_NAME = 'MOTCONSU'`).WillReturnRows(sqlmock.NewRows([]string{"COLUMN_NAME"}))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "Жалоба") {
		t.Fatalf("%+v", got)
	}
	for _, section := range got.Sections {
		if section.Key == "general_anamnesis" || section.Key == "epidemic" || section.Key == "procedures" {
			t.Fatal("a confirmed missing column must stay an empty section")
		}
	}
}

func TestVisitResult_AnamnesisColumnsPresent(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() {
		loadChartExtra = prev
		extraColMu.Lock()
		extraColReady = false
		extraColNames = nil
		extraColMu.Unlock()
	})
	extraColMu.Lock()
	extraColReady = false
	extraColNames = nil
	extraColMu.Unlock()

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-07-27 17:10:00", int64(106), "К", "П", "П", "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)TABLE_NAME = 'MOTCONSU'`).WillReturnRows(sqlmock.NewRows([]string{"COLUMN_NAME"}).
		AddRow("OBHIJ_ANAMNEZ").AddRow("EPIDANAMNEZ").AddRow("MANIPULQCII"))
	mock.ExpectQuery(`(?s)CAST\(OBHIJ_ANAMNEZ AS nvarchar\(max\)\)`).WillReturnRows(sqlmock.NewRows([]string{"A", "E", "M"}).
		AddRow("общий", "контакт", "перевязка"))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.SummaryText, "общий") || !strings.Contains(got.SummaryText, "контакт") || !strings.Contains(got.SummaryText, "перевязка") {
		t.Fatalf("%+v", got)
	}
}

func TestConsultationInPlanningWindow_HalfHour(t *testing.T) {
	slot := time.Date(2026, 7, 27, 15, 30, 0, 0, time.UTC)
	if !consultationInPlanningWindow(slot, slot) {
		t.Fatal("15:30 slot includes its own start")
	}
	if !consultationInPlanningWindow(slot, slot.Add(9*time.Minute+59*time.Second)) {
		t.Fatal("15:30 slot includes a chart just before +10 minutes")
	}
	if consultationInPlanningWindow(slot, slot.Add(10*time.Minute)) {
		t.Fatal("15:30 slot excludes +10 minutes")
	}
	if consultationInPlanningWindow(slot, time.Date(2026, 7, 27, 15, 0, 0, 0, time.UTC)) {
		t.Fatal("15:30 does not take the 15:00 chart")
	}
	evening := time.Date(2026, 7, 27, 19, 30, 0, 0, time.UTC)
	if !consultationInPlanningWindow(evening, evening.Add(5*time.Minute)) {
		t.Fatal("19:30 slot includes a chart five minutes later")
	}
}

func TestVisitResultFallback_BindsPlanningID(t *testing.T) {
	const fallback = `(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0[\s\S]*DATEADD\(minute, -10[\s\S]*m\.DATE_CONSULTATION < DATEADD\(minute, 10`
	cases := []struct {
		name  string
		start string
		id    int64
	}{
		{name: "half-hour 15:30", start: "2026-07-27 15:30", id: 30},
		{name: "half-hour 19:30", start: "2026-07-27 19:30", id: 19},
		{name: "far edge anchor", start: "2026-07-27 15:40:00", id: 40},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "EXAM", "ARRIVED"}
			mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
				tc.id, tc.start, int64(106), "К", "П", "П", "", "X", int64(1),
			))
			mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
				"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
			}))
			mock.ExpectQuery(fallback).WithArgs(
				sql.Named("pid", int64(7)),
				sql.Named("id", tc.id),
				sql.Named("start", tc.start),
			).WillReturnRows(sqlmock.NewRows([]string{
				"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
			}).AddRow(int64(77), "A", "C", "слот", "", "", ""))
			mock.ExpectQuery(`(?s)ps\.MEDECINS_ID = m\.MEDECINS_ID`).WillReturnRows(sqlmock.NewRows([]string{"PLANNING_ID"}).AddRow(tc.id))
			mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
			mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
			r := &MeRepo{db: db}
			got, err := r.VisitResultByPlanningID(context.Background(), 7, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if !got.HasProtocol || !strings.Contains(got.SummaryText, "слот") {
				t.Fatalf("%+v", got)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
