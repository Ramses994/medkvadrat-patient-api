package repo

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func init() {
	loadStudySQL = func(context.Context, *sql.DB) (studySQL, error) {
		return defaultStudySQL(), nil
	}
}

func TestBuildStudySQL_KeepsClassicColumns(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "EXT": "varchar", "IMAGE": "image",
		"PUBLISHED": "bit", "EXTERNALFILE": "bit",
	})
	if !ok || plan.list != studyListSQL || plan.pdf != studyPDFSQL {
		t.Fatal("classic IMAGES columns must keep the capped PDF query")
	}
}

func TestBuildStudySQL_MissingPublishedStaysClosed(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "EXT": "varchar", "IMAGE": "image",
		"EXTERNALFILE": "bit",
	})
	if !ok {
		t.Fatal("a readable catalog without PUBLISHED is a closed plan, not a schema error")
	}
	if strings.Contains(plan.list, "PUBLISHED") || strings.Contains(plan.pdf, "PUBLISHED") ||
		strings.Contains(plan.list, "ExternalFile") || strings.Contains(plan.pdf, "ExternalFile") ||
		strings.Contains(plan.list, "IMAGE") || strings.Contains(plan.pdf, "IMAGE") {
		t.Fatal("publication that cannot be checked must not query the table columns")
	}
	if !strings.Contains(plan.list, "1 = 0") || !strings.Contains(plan.pdf, "1 = 0") {
		t.Fatal("an unverified publication flag must match nothing")
	}
}

func TestBuildStudySQL_MissingExternalFileKeepsPublished(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "EXT": "varchar", "IMAGE": "image",
		"PUBLISHED": "bit",
	})
	if !ok || !strings.Contains(plan.list, "ISNULL(PUBLISHED, 0) = 1") || !strings.Contains(plan.pdf, "ISNULL(PUBLISHED, 0) = 1") {
		t.Fatal("PUBLISHED must stay in the query when the catalog lists it")
	}
	if strings.Contains(plan.list, "ExternalFile") || strings.Contains(plan.pdf, "ExternalFile") {
		t.Fatal("ExternalFile must not be queried when the catalog does not list it")
	}
	if !strings.Contains(plan.pdf, "DATALENGTH(IMAGE)") || !strings.Contains(plan.pdf, "@max") {
		t.Fatal("the blob cap stays when the binary column exists")
	}
}

func TestBuildStudySQL_MissingName(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "EXT": "varchar", "IMAGE": "image", "PUBLISHED": "bit",
	})
	if !ok || strings.Contains(plan.list, "NAME") || !strings.Contains(plan.list, "= 'pdf'") {
		t.Fatal("a missing NAME column must not be selected")
	}
}

func TestBuildStudySQL_MissingImage(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "EXT": "varchar", "PUBLISHED": "bit",
	})
	if !ok || strings.Contains(plan.pdf, "DATALENGTH") || !strings.Contains(plan.pdf, "1 = 0") {
		t.Fatal("without a binary column the PDF read must match nothing")
	}
	if !strings.Contains(plan.list, "ISNULL(PUBLISHED, 0) = 1") {
		t.Fatal("the list still requires the publication flag")
	}
}

func TestBuildStudySQL_NameWithoutExt(t *testing.T) {
	plan, ok := buildStudySQL(map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "PICTURE": "varbinary", "PUBLISHED": "bit",
	})
	if !ok {
		t.Fatal("expected a plan")
	}
	if strings.Contains(plan.list, "EXT") {
		t.Fatal("missing EXT must not be selected")
	}
	if !strings.Contains(plan.list, "LIKE '%.pdf'") || !strings.Contains(plan.pdf, "DATALENGTH(PICTURE)") {
		t.Fatalf("plan=%+v", plan)
	}
	if strings.Contains(plan.pdf, "PATH") || strings.Contains(plan.list, "ExternalFile") {
		t.Fatal("a path column must not be read")
	}
	if !strings.Contains(plan.list, "ISNULL(PUBLISHED, 0) = 1") {
		t.Fatal("PUBLISHED must stay in the query when the catalog lists it")
	}
}

func TestDiscoverStudySQL_CatalogErrorIsUnavailable(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)sys\.columns`).WillReturnError(errors.New("catalog down"))
	plan, cache := discoverStudySQL(context.Background(), db)
	if cache {
		t.Fatal("a failed catalog read must be tried again")
	}
	if strings.Contains(plan.list, "PUBLISHED") || strings.Contains(plan.pdf, "ExternalFile") || !strings.Contains(plan.list, "1 = 0") {
		t.Fatal("an unverified catalog must not query publication columns")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildStudySQL_RejectsUnknownTable(t *testing.T) {
	if _, ok := buildStudySQL(map[string]string{"NAME": "varchar"}); ok {
		t.Fatal("IMAGES_ID and PATIENTS_ID are required")
	}
}

func TestStudiesByPatient_ClassifiesWithoutFilename(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(sqlmock.NewRows([]string{"ID", "NAME", "EXT"}).
		AddRow(int64(4), "ЭКГ 01.01.pdf", "pdf").
		AddRow(int64(5), "КДЛ (Результат исследования).pdf", "pdf").
		AddRow(int64(6), "снимок.jpg", "jpg"))
	r := &MeRepo{db: db}
	got, err := r.StudiesByPatient(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if got[0].Kind != "ecg" || got[0].Title != "ЭКГ" || strings.Contains(got[0].Title, "pdf") {
		t.Fatalf("%+v", got[0])
	}
	if got[1].Kind != "lab" || got[1].Title != "Лабораторное исследование" {
		t.Fatalf("%+v", got[1])
	}
}

func TestStudyPDF_OwnerAndMagic(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(
		sqlmock.NewRows([]string{"IMAGE"}).AddRow([]byte("%PDF-1.4\nok")),
	)
	r := &MeRepo{db: db}
	got, err := r.StudyPDF(context.Background(), 7, 4)
	if err != nil || string(got) != "%PDF-1.4\nok" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestStudyPDF_EmptyIsNotFound(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(sqlmock.NewRows([]string{"IMAGE"}).AddRow([]byte{}))
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestStudyPDF_ForeignMissing(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 99)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestStudyPDF_DBError(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnError(errors.New("driver boom"))
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if err == nil || errors.Is(err, ErrStudyNotFound) || !strings.Contains(err.Error(), "visit study pdf") {
		t.Fatalf("err=%v", err)
	}
}

func TestStudiesSQL_BindsPatient(t *testing.T) {
	src, err := os.ReadFile("me_study.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	if strings.Count(body, "PATIENTS_ID = @pid") < 2 {
		t.Fatal("list and pdf must filter by patient")
	}
	if strings.Contains(body, "%q") || strings.Contains(body, "%v") {
		t.Fatal("study repo must not format raw values")
	}
	if strings.Count(body, "dbo.IMAGES") < 2 {
		t.Fatal("metadata and reads must name dbo.IMAGES")
	}
	if !strings.Contains(body, "DATALENGTH(IMAGE)") || !strings.Contains(body, "@max") || !strings.Contains(body, "studyPDFMaxBytes") {
		t.Fatal("pdf bytes must be capped in SQL before the blob is read")
	}
	listEnd := strings.Index(body, "func (r *MeRepo) StudyPDF")
	list := body
	if listEnd > 0 {
		list = body[:listEnd]
	}
	if !strings.Contains(list, "SELECT TOP 100") || !strings.Contains(list, "= 'pdf'") {
		t.Fatal("pdf filter must apply before TOP 100")
	}
	if !strings.Contains(body, "ISNULL(PUBLISHED, 0) = 1") || !strings.Contains(body, "ISNULL(ExternalFile, 0) = 0") {
		t.Fatal("published in-database images are the attachments the cabinet can show")
	}
	if !strings.Contains(body, "0x255044462D") {
		t.Fatal("a PDF header must qualify an attachment whose name has no extension")
	}
	if studyPDFMaxBytes != 12<<20 {
		t.Fatalf("cap=%d", studyPDFMaxBytes)
	}
}

func TestStudyPDF_RejectsFalseHeader(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)DATALENGTH\(IMAGE\)`).WillReturnRows(
		sqlmock.NewRows([]string{"IMAGE"}).AddRow([]byte("%PDF_NOT_A_DOCUMENT")),
	)
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestStudyPDF_OversizedSQLNull(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)DATALENGTH\(IMAGE\) BETWEEN 1 AND @max`).WillReturnRows(
		sqlmock.NewRows([]string{"IMAGE"}).AddRow(nil),
	)
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestClassifyStudy_KDL(t *testing.T) {
	kind, title := classifyStudy("КДЛ (Результат исследования).pdf")
	if kind != "lab" || title != "Лабораторное исследование" {
		t.Fatalf("%s %s", kind, title)
	}
}

func TestAssembleVisitSections_SkipsEmpty(t *testing.T) {
	got := assembleVisitSections(visitProtocolTexts{
		Complaints:    "боль",
		TreatmentPlan: "постельный",
		FollowUp:      "через 2 недели",
	})
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got[0].Key != "complaints" || got[1].Key != "treatment_plan" || got[2].Key != "follow_up" {
		t.Fatalf("%+v", got)
	}
}
