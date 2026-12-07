package repo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func init() {
	visitLifeHistory = func(context.Context, *sql.DB, int64, int64) (string, error) {
		return "", nil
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
	if !strings.Contains(body, "m.PLANNING_ID IS NULL") {
		t.Fatal("time fallback must ignore charts already linked to a booking")
	}
	if !strings.Contains(body, "DATEADD(minute, -10") || !strings.Contains(body, "DATEADD(minute, 10") {
		t.Fatal("time fallback must stay inside ten minutes")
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
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(77), "A", "C", "Жалоба без связи", "", "", ""))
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
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL`).WillReturnRows(sqlmock.NewRows([]string{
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
}
