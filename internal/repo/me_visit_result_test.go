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
	loadVisitServices = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitService, error) {
		return nil, nil
	}
	loadVisitReferrals = func(context.Context, *sql.DB, int64, int64, int64, sql.NullTime, bool) ([]VisitReferral, error) {
		return nil, nil
	}
	planningDayUnique = func(context.Context, *sql.DB, int64, int64, sql.NullTime) (bool, error) {
		return false, nil
	}
	loadChartStudyForms = func(context.Context, *sql.DB, int64, int64) (chartStudyForms, error) {
		return chartStudyForms{}, nil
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "Каширка", "Иванов", "Иван", "", int64(2), "", "Терапия", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL`).WillReturnError(sql.ErrNoRows)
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
	if strings.Count(body, "visitInSlotSQL") < 3 {
		t.Fatal("forward and reverse search must share the half-open slot window")
	}
	if strings.Contains(body, "DATEADD(minute, -30, m.DATE_CONSULTATION)") {
		t.Fatal("the reverse search must not center the window on the chart")
	}
	if strings.Contains(body, "TRY_CONVERT") {
		t.Fatal("the anchor must be the planning datetime, not a converted display string")
	}
	if !strings.Contains(body, "p.HEURE BETWEEN 0 AND 2359") || !strings.Contains(body, "CAST(CAST(p.DATE_CONS AS date) AS datetime)") {
		t.Fatal("HEURE is added to the calendar date only, and only when it is a valid clock")
	}
	if !strings.Contains(body, "planningHistoryVisibilitySQL()") {
		t.Fatal("the visit must use the shared history visibility rule")
	}
	if !strings.Contains(body, "PATIENTS_ID = @pid") ||
		(!strings.Contains(body, "ORDER BY N_LINE, DATA22_ID") && !strings.Contains(body, "ORDER BY d.N_LINE, d.DATA22_ID")) {
		t.Fatal("DATA22 must stay on this patient and keep line order")
	}
	if strings.Contains(body, "CURRENT_LINE") {
		t.Fatal("DATA22 must not drop rows by CURRENT_LINE")
	}
	if strings.Contains(body, "ISTORIQ_ZHIZNI") || strings.Contains(body, "ANAMNEZ_ZHIZNI") {
		t.Fatal("MOTCONSU has no ZHIZN column")
	}
	if !strings.Contains(body, "OBHIJ_ANAMNEZ") || !strings.Contains(body, "EPIDANAMNEZ") || !strings.Contains(body, "MANIPULQCII") {
		t.Fatal("confirmed anamnesis columns must be checked before they are read")
	}
	if !strings.Contains(body, "ps.MEDECINS_ID = m.MEDECINS_ID") || !strings.Contains(body, "ISNULL(m.PUBLISHED, 0)") {
		t.Fatal("fallback must refuse a chart that also matches another same-doctor booking, and publication is a separate flag")
	}
	if !strings.Contains(body, "AUTO_PUBLIC") || !strings.Contains(body, "MODELS") {
		t.Fatal("AUTO_PUBLIC from MODELS is required for publication variant C")
	}
	if !strings.Contains(body, "CIM10") || !strings.Contains(body, "SS_LKA_CIM10") {
		t.Fatal("DATA22 must join CIM10 for numeric diagnosis codes")
	}
	if !strings.Contains(body, "DATEADD(minute, -30") || !strings.Contains(body, "DATEADD(minute, 30") {
		t.Fatal("fallback window must be ±30 minutes")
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "Петров", "П", "", int64(2), "", "Приём", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "Жалоба", "", "Осмотр ок", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnRows(sqlmock.NewRows([]string{"DIAGNOZ", "STROKA", "BASIS", "ITOG", "KOMMENTARIJ", "CIM_DESC", "CIM_CODE"}).AddRow(
		"   ", "Строка", driver.Value(nil), "Итог", driver.Value(nil), "", "",
	))
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnRows(sqlmock.NewRows([]string{
		"THERAPY", "REKOMENDACII", "ORDERS", "PLAN", "RETURN_AT", "NEXT_AT", "COMMENT",
	}).AddRow("", "Пить воду", "", "", nil, nil, "контроль"))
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
	if keys["diagnosis"] != "Строка" || keys["diagnosis_outcome"] != "Итог" || keys["recommendations"] != "Пить воду" || keys["return_comment"] != "контроль" {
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "t", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "t", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(1), "A", "C", int64(1), int64(0), "older", "", "", "").
		AddRow(int64(2), "A", "C", int64(1), int64(0), "newer", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(42), "A", "C", int64(1), int64(0), "only", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(0),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "Жалоба", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", int64(1), int64(0), "Жалоба без связи", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(1), "A", "C", int64(1), int64(0), "one", "", "", "").AddRow(int64(2), "A", "C", int64(1), int64(0), "two", "", "", ""))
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
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(55)),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", int64(1), int64(0), "shared", "", "", ""))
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
	if !consultationInPlanningWindow(start, start.Add(-30*time.Minute)) {
		t.Fatal("thirty minutes before the booking is inside the window")
	}
	if consultationInPlanningWindow(start, start.Add(-30*time.Minute-time.Second)) {
		t.Fatal("earlier than thirty minutes is outside")
	}
	if !consultationInPlanningWindow(start, start.Add(30*time.Minute-time.Second)) {
		t.Fatal("just before thirty minutes after the booking is inside")
	}
	if consultationInPlanningWindow(start, start.Add(30*time.Minute)) {
		t.Fatal("exactly thirty minutes after the booking is outside")
	}
}

func TestVisitResult_AnamnesisSchemaError(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() { loadChartExtra = prev })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", int64(1), int64(0), "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)CAST\(m\.OBHIJ_ANAMNEZ AS nvarchar\(max\)\)`).WillReturnError(errors.New("schema down"))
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
	t.Cleanup(func() { loadChartExtra = prev })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", int64(1), int64(0), "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)CAST\(m\.OBHIJ_ANAMNEZ AS nvarchar\(max\)\)`).WillReturnRows(sqlmock.NewRows([]string{
		"A", "E", "M", "REC", "PUB", "AUTO",
	}).AddRow("", "", "", "A", int64(1), int64(0)))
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

func TestVisitResult_PublicationRevokedBetweenReads(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() { loadChartExtra = prev })

	for _, tc := range []struct {
		name string
		rows *sqlmock.Rows
		err  error
	}{
		{
			name: "gone",
			err:  sql.ErrNoRows,
		},
		{
			name: "unpublished",
			rows: sqlmock.NewRows([]string{"A", "E", "M", "REC", "PUB", "AUTO"}).
				AddRow("анамнез", "", "", "A", int64(0), int64(0)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
			mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
				int64(55), "2026-06-01 10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
			))
			mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
				"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
			}).AddRow(int64(77), "A", "C", int64(1), int64(0), "Жалоба", "История", "Осмотр", ""))
			q := mock.ExpectQuery(`(?s)CAST\(m\.OBHIJ_ANAMNEZ AS nvarchar\(max\)\)`)
			if tc.err != nil {
				q.WillReturnError(tc.err)
			} else {
				q.WillReturnRows(tc.rows)
			}
			r := &MeRepo{db: db}
			got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
			if err != nil {
				t.Fatal(err)
			}
			if got.HasProtocol || got.SummaryText != "" || len(got.Sections) != 0 || got.PlanningID != 55 {
				t.Fatalf("a revoked chart must stay a header: %+v", got)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVisitText_AcceptsBytes(t *testing.T) {
	var got textValue
	if err := got.Scan("осмотр"); err != nil || got.String != "осмотр" {
		t.Fatalf("scan string: %q %v", got.String, err)
	}
	if err := got.Scan([]byte("осмотр")); err != nil || got.String != "осмотр" {
		t.Fatalf("scan bytes: %q %v", got.String, err)
	}
	long := strings.Repeat("я", 4500)
	if err := got.Scan([]byte(long)); err != nil || got.String != long || len([]byte(long)) <= 8000 {
		t.Fatal("a long memo must survive a byte scan")
	}
	if err := got.Scan(struct{}{}); err == nil {
		t.Fatal("an unknown driver value must fail closed")
	}
	if trimText(textValue{Valid: true, String: " \n\t "}) != "" {
		t.Fatal("whitespace is an empty section")
	}
}

func TestChartPublished_DisputedCombinations(t *testing.T) {
	if chartPublished("W", false, false) || chartPublished("A", false, false) || chartPublished("", false, false) {
		t.Fatal("without PUBLISHED and without AUTO_PUBLIC the chart stays hidden")
	}
	if chartPublished("", true, false) || chartPublished("C", true, true) {
		t.Fatal("completion alone does not publish a chart")
	}
	if !chartPublished("A", true, false) || !chartPublished("W", true, false) {
		t.Fatal("a published signed chart, or one that does not need a signature, is shown")
	}
	if !chartPublished("W", false, true) || !chartPublished("A", false, true) {
		t.Fatal("AUTO_PUBLIC must show A/W charts when PUBLISHED is off")
	}
	if chartPublished("D", true, true) || chartPublished("X", false, true) {
		t.Fatal("deleted or cancelled records stay hidden")
	}
}

func TestVisitResult_NullStartKeepsHeader(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), nil, int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.StartsAt != "" || got.PlanningID != 55 {
		t.Fatalf("a missing clock must stay a header: %+v", got)
	}
}

func TestSlotWindow_ChartAt1700AlsoMatches1710(t *testing.T) {
	chart := time.Date(2026, 10, 6, 17, 0, 0, 0, time.UTC)
	if !consultationInPlanningWindow(chart, chart) {
		t.Fatal("17:00 chart belongs to the 17:00 slot")
	}
	if !consultationInPlanningWindow(chart.Add(10*time.Minute), chart) {
		t.Fatal("17:00 stays inside the ±30 minute window of 17:10")
	}
	if !consultationInPlanningWindow(chart, chart.Add(29*time.Minute)) {
		t.Fatal("+29 minutes stays inside the half-open window")
	}
	if consultationInPlanningWindow(chart, chart.Add(30*time.Minute)) {
		t.Fatal("+30 minutes is outside the half-open window")
	}
}

func TestFormatChartTime_MidnightIsDateOnly(t *testing.T) {
	midnight := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	if formatChartTime(sql.NullTime{Valid: true, Time: midnight}) != "06.10.2026" {
		t.Fatal("midnight must not look like a booked clock time")
	}
	timed := time.Date(2026, 10, 6, 17, 10, 0, 0, time.UTC)
	if formatChartTime(sql.NullTime{Valid: true, Time: timed}) != "06.10.2026 17:10" {
		t.Fatal("a confirmed clock time stays")
	}
}

func TestVisitResult_ClosedDirectChartDoesNotFallback(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-10-06 17:10", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "", "S", int64(0), int64(0), "черновик", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" || got.PlanningID != 55 {
		t.Fatalf("an unpublished direct chart must stay a header: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResult_NoChartInWindowKeepsHeader(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-10-06 17:10", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" || got.StartsAt != "2026-10-06 17:10" {
		t.Fatalf("a slot without a chart must stay a header: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVisitResult_AnamnesisColumnsPresent(t *testing.T) {
	prev := loadChartExtra
	loadChartExtra = loadVisitChartExtra
	t.Cleanup(func() { loadChartExtra = prev })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-07-27 17:10:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", int64(1), int64(0), "Жалоба", "", "", ""))
	mock.ExpectQuery(`(?s)CAST\(m\.OBHIJ_ANAMNEZ AS nvarchar\(max\)\)`).WillReturnRows(sqlmock.NewRows([]string{
		"A", "E", "M", "REC", "PUB", "AUTO",
	}).AddRow("общий", "контакт", "перевязка", "A", int64(1), int64(0)))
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
	if !consultationInPlanningWindow(slot, slot.Add(29*time.Minute+59*time.Second)) {
		t.Fatal("15:30 slot includes a chart just before +30 minutes")
	}
	if consultationInPlanningWindow(slot, slot.Add(30*time.Minute)) {
		t.Fatal("15:30 slot excludes +30 minutes")
	}
	if !consultationInPlanningWindow(slot, slot.Add(29*time.Minute)) {
		t.Fatal("15:30 slot includes +29 minutes")
	}
	if consultationInPlanningWindow(slot, time.Date(2026, 7, 27, 14, 59, 0, 0, time.UTC)) {
		t.Fatal("15:30 does not take a chart before -30 minutes")
	}
	evening := time.Date(2026, 7, 27, 19, 30, 0, 0, time.UTC)
	if !consultationInPlanningWindow(evening, evening.Add(5*time.Minute)) {
		t.Fatal("19:30 slot includes a chart five minutes later")
	}
}

func TestVisitResultFallback_BindsPlanningID(t *testing.T) {
	const fallback = `(?s)m\.PLANNING_ID IS NULL[\s\S]*m\.PLANNING_ID = 0[\s\S]*DATEADD\(minute, -30[\s\S]*m\.DATE_CONSULTATION < DATEADD\(minute, 30`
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
			cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
			mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
				tc.id, tc.start, int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
			))
			mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
				"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
			}))
			mock.ExpectQuery(fallback).WithArgs(
				sql.Named("pid", int64(7)),
				sql.Named("id", tc.id),
			).WillReturnRows(sqlmock.NewRows([]string{
				"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
			}).AddRow(int64(77), "A", "C", int64(1), int64(0), "слот", "", "", ""))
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
