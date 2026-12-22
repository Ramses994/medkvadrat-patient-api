package repo

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func init() {
	loadChartStudyForms = func(context.Context, *sql.DB, int64, int64) (chartStudyForms, error) {
		return chartStudyForms{}, nil
	}
}

func TestVisitResult_AutoPublicShowsUnsigned(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-07-27 17:10", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m[\s\S]*m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(11262465), "W", "C", int64(0), int64(1), "Жалоба", "", "Осмотр", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnRows(sqlmock.NewRows([]string{
		"DIAGNOZ", "STROKA", "BASIS", "ITOG", "KOMMENTARIJ", "CIM_DESC", "CIM_CODE",
	}).AddRow("текст диагноза", "", "", "", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "Жалоба") || !strings.Contains(got.SummaryText, "текст диагноза") {
		t.Fatalf("AUTO_PUBLIC W chart must show: %+v", got)
	}
}

func TestVisitResult_NoAutoPublicKeepsHeader(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(55), "2026-08-19 19:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)FROM MOTCONSU m`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(28801), "W", "", int64(0), int64(0), "", "", "", ""))
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasProtocol || got.SummaryText != "" {
		t.Fatalf("type without AUTO_PUBLIC and PUBLISHED must stay empty: %+v", got)
	}
}

func TestResolveDiagnosisText(t *testing.T) {
	if got := resolveDiagnosisText("Гипертензия", "desc", "I10"); got != "Гипертензия" {
		t.Fatalf("visible text wins: %q", got)
	}
	if got := resolveDiagnosisText("12345", "Гипертензия [I10]", "I10"); got != "Гипертензия [I10]" {
		t.Fatalf("numeric code uses CIM10 description: %q", got)
	}
	if got := resolveDiagnosisText("12345", "", "I10"); got != "I10" {
		t.Fatalf("numeric code falls back to CIM10 code: %q", got)
	}
	if got := resolveDiagnosisText("12345", "", ""); got != "12345" {
		t.Fatalf("without CIM10 keep the original: %q", got)
	}
	if looksNumericCode("I10") || looksNumericCode("") || !looksNumericCode("42") {
		t.Fatal("looksNumericCode bounds")
	}
}

func TestChooseDiagnosisSource_NumericDoesNotDisplaceStroka(t *testing.T) {
	if got := chooseDiagnosisSource("99901", "Гипертензия"); got != "Гипертензия" {
		t.Fatalf("visible STROKA must win over numeric DIAGNOZ: %q", got)
	}
	if got := chooseDiagnosisSource("Гипертензия", "другой"); got != "Гипертензия" {
		t.Fatalf("non-numeric DIAGNOZ wins: %q", got)
	}
	if got := chooseDiagnosisSource("99901", ""); got != "99901" {
		t.Fatalf("numeric DIAGNOZ alone stays for CIM10: %q", got)
	}
	if got := chooseDiagnosisSource("", "текст"); got != "текст" {
		t.Fatalf("STROKA alone: %q", got)
	}
	if got := resolveDiagnosisText(chooseDiagnosisSource("99901", "Гипертензия"), "CIM", "I10"); got != "Гипертензия" {
		t.Fatalf("CIM10 must not replace visible STROKA: %q", got)
	}
}

func TestVisitResult_NumericDiagnosisUsesCIM10(t *testing.T) {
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
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnRows(sqlmock.NewRows([]string{
		"DIAGNOZ", "STROKA", "BASIS", "ITOG", "KOMMENTARIJ", "CIM_DESC", "CIM_CODE",
	}).AddRow("99901", "", "", "", "", "Расшифровка МКБ", "J06.9"))
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.SummaryText, "Расшифровка МКБ") || strings.Contains(got.SummaryText, "99901") {
		t.Fatalf("expected CIM10 description, got %q", got.SummaryText)
	}
}

func TestVisitResult_NumericDiagnozKeepsVisibleStroka(t *testing.T) {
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
	}).AddRow(int64(900), "A", "C", int64(1), int64(0), "", "", "", ""))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnRows(sqlmock.NewRows([]string{
		"DIAGNOZ", "STROKA", "BASIS", "ITOG", "KOMMENTARIJ", "CIM_DESC", "CIM_CODE",
	}).AddRow("99901", "Видимый текст строки", "", "", "", "CIM должен проиграть", "J06.9"))
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 55)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.SummaryText, "Видимый текст строки") {
		t.Fatalf("expected STROKA text, got %q", got.SummaryText)
	}
	if strings.Contains(got.SummaryText, "99901") || strings.Contains(got.SummaryText, "CIM должен проиграть") {
		t.Fatalf("numeric DIAGNOZ/CIM10 must not displace STROKA: %q", got.SummaryText)
	}
}

func TestVisitResult_UnlinkedWithin29Minutes(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cols := []string{"PLANNING_ID", "STARTS", "BRANCH_ID", "BRANCH_CODE", "NOM", "PRENOM", "PAT", "PL_EXAM_ID", "EXAM_WEB", "EXAM", "ARRIVED"}
	mock.ExpectQuery(`(?s)FROM PLANNING p`).WillReturnRows(sqlmock.NewRows(cols).AddRow(
		int64(11796490), "2026-10-06 17:00:00", int64(106), "К", "П", "П", "", int64(2), "", "X", int64(1),
	))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID = @id`).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}))
	mock.ExpectQuery(`(?s)m\.PLANNING_ID IS NULL[\s\S]*DATEADD\(minute, -30`).WithArgs(
		sql.Named("pid", int64(7)),
		sql.Named("id", int64(11796490)),
	).WillReturnRows(sqlmock.NewRows([]string{
		"MOTCONSU_ID", "REC", "CONS", "PUB", "AUTO", "MOTIF", "HIST", "EXAM", "NAP",
	}).AddRow(int64(11297413), "W", "C", int64(0), int64(1), "в окне", "", "", ""))
	mock.ExpectQuery(`(?s)ps\.MEDECINS_ID = m\.MEDECINS_ID`).WillReturnRows(sqlmock.NewRows([]string{"PLANNING_ID"}).AddRow(int64(11796490)))
	mock.ExpectQuery(`(?s)FROM DATA22`).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`(?s)FROM DATA24`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	got, err := r.VisitResultByPlanningID(context.Background(), 7, 11796490)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasProtocol || !strings.Contains(got.SummaryText, "в окне") {
		t.Fatalf("%+v", got)
	}
}
