package repo

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func studyErrKind(err error) string {
	if err == nil {
		return "nil"
	}
	switch {
	case errors.Is(err, ErrStudyNotFound):
		return "not_found"
	case errors.Is(err, ErrStudyUnavailable):
		return "unavailable"
	default:
		return "other"
	}
}

func init() {
	loadStudySQL = func(context.Context, *sql.DB) (studySQL, error) {
		return defaultStudySQLFile(), nil
	}
}

func TestBuildStudySQL_FileNameSchema(t *testing.T) {
	plan, ok := buildStudySQL(context.Background(), nil, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar",
		"PUBLISHED": "bit", "EXTERNALFILE": "bit", "VIRTUAL_DISKS_ID": "int",
	})
	if !ok || plan.mode != studyModeFile {
		t.Fatalf("file_schema plan_ok=%t mode_ok=%t", ok, ok && plan.mode == studyModeFile)
	}
	if !strings.Contains(plan.list, "FileName") || !strings.Contains(plan.list, "VIRTUAL_DISKS_ID") {
		t.Fatal("list must use FileName and VIRTUAL_DISKS_ID")
	}
	// Avoid false positives from FileName containing "NAME".
	for _, forbidden := range []string{" IMAGE", " IMAGE,", "NAME AS", "CAST(NAME", "EXT AS", "CAST(EXT", "SUBSTRING(IMAGE"} {
		if strings.Contains(plan.list, forbidden) {
			t.Fatalf("classic column %q must not appear for the file schema", forbidden)
		}
	}
	if !strings.Contains(plan.list, "ISNULL(im.PUBLISHED, 0) = 1") || !strings.Contains(plan.list, "ExternalFile") {
		t.Fatal("publication and ExternalFile filters stay")
	}
	if !strings.Contains(plan.meta, "FileName") || plan.pdf != "" {
		t.Fatal("file mode reads metadata, not a blob column")
	}
	if strings.Contains(plan.meta, "FOLDER") {
		t.Fatal("FOLDER must not appear in meta when the catalog does not list it")
	}
}

func TestBuildStudySQL_FileNameWithFolderJoinsRelativePath(t *testing.T) {
	plan, ok := buildStudySQL(context.Background(), nil, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar", "FOLDER": "varchar",
		"PUBLISHED": "bit", "EXTERNALFILE": "bit", "VIRTUAL_DISKS_ID": "int",
	})
	if !ok || plan.mode != studyModeFile {
		t.Fatalf("file_folder_schema plan_ok=%t mode_ok=%t", ok, ok && plan.mode == studyModeFile)
	}
	if !strings.Contains(plan.meta, "FOLDER") || !strings.Contains(plan.meta, "FileName") {
		t.Fatal("meta must concatenate FOLDER and FileName for on-disk relative paths")
	}
	if !strings.Contains(plan.meta, "CAST(FOLDER AS varchar(400))") {
		t.Fatal("FOLDER must be cast before concatenation")
	}
	// List selects FOLDER for classifyStudy context; open path still joins in meta.
	if !strings.Contains(plan.list, "FOLDER") {
		t.Fatal("list must select FOLDER for classification")
	}
}

func TestBuildStudySQL_KeepsClassicColumns(t *testing.T) {
	plan, ok := buildStudySQL(context.Background(), nil, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "NAME": "varchar", "EXT": "varchar", "IMAGE": "image",
		"PUBLISHED": "bit", "EXTERNALFILE": "bit",
	})
	if !ok || plan.mode != studyModeBlob || plan.list != studyListSQLBlob || plan.pdf != studyPDFSQLBlob {
		t.Fatal("classic IMAGES columns must keep the capped PDF query")
	}
}

func TestBuildStudySQL_MissingPublishedStaysClosed(t *testing.T) {
	plan, ok := buildStudySQL(context.Background(), nil, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar",
		"EXTERNALFILE": "bit", "VIRTUAL_DISKS_ID": "int",
	})
	if !ok {
		t.Fatal("a readable catalog without PUBLISHED is a closed plan, not a schema error")
	}
	if strings.Contains(plan.list, "PUBLISHED") || !strings.Contains(plan.list, "1 = 0") {
		t.Fatal("an unverified publication flag must match nothing")
	}
}

func TestBuildStudySQL_MissingExternalFileKeepsPublished(t *testing.T) {
	plan, ok := buildStudySQL(context.Background(), nil, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar",
		"PUBLISHED": "bit", "VIRTUAL_DISKS_ID": "int",
	})
	if !ok || !strings.Contains(plan.list, "ISNULL(im.PUBLISHED, 0) = 1") {
		t.Fatal("PUBLISHED must stay in the query when the catalog lists it")
	}
	if strings.Contains(plan.list, "ExternalFile") || strings.Contains(plan.meta, "ExternalFile") {
		t.Fatal("ExternalFile must not be queried in list or meta when the catalog does not list it")
	}
	if !strings.Contains(plan.meta, "CAST(0 AS int)") {
		t.Fatal("meta must still return a zero ExternalFile stand-in when the column is absent")
	}
}

func TestDiscoverStudySQL_CatalogErrorIsUnavailable(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)sys\.columns`).WillReturnError(errors.New("catalog down"))
	plan, cache := discoverStudySQL(context.Background(), db)
	if cache {
		t.Fatal("a failed catalog read must be tried again")
	}
	if plan.mode != studyModeUnavailable || !strings.Contains(plan.list, "1 = 0") {
		t.Fatal("an unverified catalog must not query publication columns")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal("mock_expectations")
	}
}

func TestBuildStudySQL_RejectsUnknownTable(t *testing.T) {
	if _, ok := buildStudySQL(context.Background(), nil, map[string]string{"FILENAME": "varchar"}); ok {
		t.Fatal("IMAGES_ID and PATIENTS_ID are required")
	}
}

func TestStudiesByPatient_ClassifiesWithoutFilename(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	root := t.TempDir()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(sqlmock.NewRows([]string{"ID", "NAME", "EXT", "DISK", "CONSULT", "CREATED", "FOLDER"}).
		AddRow(int64(4), "ЭКГ 01.01.pdf", "pdf", int64(12), time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), nil, "").
		AddRow(int64(5), "КДЛ (Результат исследования).pdf", "pdf", int64(12), nil, time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC), "").
		AddRow(int64(6), "снимок.jpg", "jpg", int64(12), nil, nil, ""))
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: root}}
	got, err := r.StudiesByPatient(context.Background(), 7)
	if err != nil {
		t.Fatal("study_read")
	}
	if len(got) != 2 {
		t.Fatalf("n=%d", len(got))
	}
	if got[0].Kind != "ecg" || got[0].Title != "ЭКГ" || strings.Contains(got[0].Title, "pdf") {
		t.Fatalf("ecg kind/title")
	}
	if got[0].StudyDate == nil || got[0].Availability != StudyUnknown || got[0].Description == "" {
		t.Fatalf("ecg meta")
	}
	if got[1].Kind != "lab" || got[1].Title != "КДЛ (Результат исследования)" {
		t.Fatalf("lab kind/title")
	}
}

func TestStudyPDF_FileModeUnavailableWithoutAllowlist(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*Images_ID = @id`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("report.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyUnavailable) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeReadsAllowlistedRoot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.pdf")
	if err := os.WriteFile(path, []byte("%PDF-1.4\nok"), 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*Images_ID = @id`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("report.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	got, err := r.StudyPDF(context.Background(), 7, 4)
	if err != nil || string(got) != "%PDF-1.4\nok" {
		t.Fatalf("pdf_ok=%t kind=%s", err == nil && string(got) == "%PDF-1.4\nok", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeRejectsPathEscape(t *testing.T) {
	dir := t.TempDir()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("../secret.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) && !errors.Is(err, ErrStudyUnavailable) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyRelPath_KeepsSubdirRejectsEscape(t *testing.T) {
	want := filepath.Join("folder", "report.pdf")
	got, ok := studyRelPath(`folder/report.pdf`)
	if !ok || got != want {
		t.Fatalf("subdir_rel ok=%t match=%t", ok, got == want)
	}
	if _, ok := studyRelPath(`../secret.pdf`); ok {
		t.Fatal("parent escape must fail")
	}
	if _, ok := studyRelPath(`/etc/passwd.pdf`); ok {
		t.Fatal("absolute path must fail")
	}
	if _, ok := studyRelPath(`C:\windows\secret.pdf`); ok {
		t.Fatal("volume path must fail")
	}
	if _, ok := studyRelPath(``); ok {
		t.Fatal("empty name must fail")
	}
}

func TestStudyPDF_FileModeUsesExactRelativePath(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "folder")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal("fixture_mkdir")
	}
	// Same base name in root must not be preferred over the MIS relative path.
	if err := os.WriteFile(filepath.Join(dir, "report.pdf"), []byte("%PDF-1.4\nwrong"), 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	if err := os.WriteFile(filepath.Join(sub, "report.pdf"), []byte("%PDF-1.4\nok"), 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow(`folder/report.pdf`, int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	got, err := r.StudyPDF(context.Background(), 7, 4)
	if err != nil || string(got) != "%PDF-1.4\nok" {
		t.Fatalf("pdf_ok=%t kind=%s", err == nil && string(got) == "%PDF-1.4\nok", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeReadsFolderJoinedWindowsRelativePath(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "2026-06", "1587578")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal("fixture_mkdir")
	}
	if err := os.WriteFile(filepath.Join(sub, "report.pdf"), []byte("%PDF-1.4\nok"), 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	// Meta returns FOLDER + FileName the way Medialog stores it (backslash separators).
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow(`2026-06\1587578\report.pdf`, int64(2), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{2: dir}}
	got, err := r.StudyPDF(context.Background(), 1587578, 4)
	if err != nil || string(got) != "%PDF-1.4\nok" {
		t.Fatalf("pdf_ok=%t kind=%s", err == nil && string(got) == "%PDF-1.4\nok", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.pdf")
	if err := os.WriteFile(target, []byte("%PDF-1.4\nleak"), 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	link := filepath.Join(dir, "link.pdf")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlink not supported")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("link.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) && !errors.Is(err, ErrStudyUnavailable) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeRejectsOversized(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.pdf")
	// Header plus just over the cap.
	body := append([]byte("%PDF-1.4\n"), make([]byte, studyPDFMaxBytes)...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal("fixture_write")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("big.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyPDF_FileModeRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nested.pdf"), 0o700); err != nil {
		t.Fatal("fixture_mkdir")
	}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(
		sqlmock.NewRows([]string{"NAME", "DISK", "EXTFILE", "PUB"}).
			AddRow("nested.pdf", int64(12), int64(0), int64(1)),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: dir}}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestMapStudyOpenError_NotFoundVsUnavailable(t *testing.T) {
	if !errors.Is(mapStudyOpenError(os.ErrNotExist), ErrStudyNotFound) {
		t.Fatal("missing file is 404")
	}
	if !errors.Is(mapStudyOpenError(fs.ErrNotExist), ErrStudyNotFound) {
		t.Fatal("fs missing is 404")
	}
	escape := &os.PathError{Op: "openat", Path: "x", Err: errors.New("path escapes from parent")}
	if !errors.Is(mapStudyOpenError(escape), ErrStudyNotFound) {
		t.Fatal("path escape is policy 404")
	}
	if !errors.Is(mapStudyOpenError(os.ErrPermission), ErrStudyUnavailable) {
		t.Fatal("permission is 503")
	}
	if !errors.Is(mapStudyOpenError(fs.ErrPermission), ErrStudyUnavailable) {
		t.Fatal("fs permission is 503")
	}
	if !errors.Is(mapStudyOpenError(errors.New("i/o timeout")), ErrStudyUnavailable) {
		t.Fatal("storage/io is 503")
	}
}

func TestStudyPDF_BlobOwnerAndMagic(t *testing.T) {
	prev := loadStudySQL
	loadStudySQL = func(context.Context, *sql.DB) (studySQL, error) {
		return defaultStudySQLBlob(), nil
	}
	t.Cleanup(func() { loadStudySQL = prev })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(
		sqlmock.NewRows([]string{"IMAGE"}).AddRow([]byte("%PDF-1.4\nok")),
	)
	r := &MeRepo{db: db}
	got, err := r.StudyPDF(context.Background(), 7, 4)
	if err != nil || string(got) != "%PDF-1.4\nok" {
		t.Fatalf("pdf_ok=%t kind=%s", err == nil && string(got) == "%PDF-1.4\nok", studyErrKind(err))
	}
}

func TestStudyPDF_BlobEmptyIsNotFound(t *testing.T) {
	prev := loadStudySQL
	loadStudySQL = func(context.Context, *sql.DB) (studySQL, error) {
		return defaultStudySQLBlob(), nil
	}
	t.Cleanup(func() { loadStudySQL = prev })

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnRows(sqlmock.NewRows([]string{"IMAGE"}).AddRow([]byte{}))
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyPDF_ForeignMissing(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnError(sql.ErrNoRows)
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 99)
	if !errors.Is(err, ErrStudyNotFound) {
		t.Fatalf("kind=%s", studyErrKind(err))
	}
}

func TestStudyPDF_DBError(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES`).WillReturnError(errors.New("driver boom"))
	r := &MeRepo{db: db}
	_, err = r.StudyPDF(context.Background(), 7, 4)
	wrapped := err != nil && !errors.Is(err, ErrStudyNotFound) && strings.Contains(err.Error(), "visit study pdf")
	if err == nil || !wrapped {
		t.Fatalf("kind=%s wrapped=%t", studyErrKind(err), wrapped)
	}
}

func TestStudiesSQL_BindsPatient(t *testing.T) {
	src, err := os.ReadFile("me_study.go")
	if err != nil {
		t.Fatal("read_source")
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
	if !strings.Contains(body, "FileName") || !strings.Contains(body, "VIRTUAL_DISKS_ID") {
		t.Fatal("file-based Medialog schema must be supported")
	}
	if !strings.Contains(body, "ISNULL(PUBLISHED, 0) = 1") || !strings.Contains(body, "ISNULL(ExternalFile, 0) = 0") {
		t.Fatal("published in-database images are the attachments the cabinet can show")
	}
	if studyPDFMaxBytes != 12<<20 {
		t.Fatalf("cap=%d", studyPDFMaxBytes)
	}
}

func TestParseVirtualDiskRoots(t *testing.T) {
	got := ParseVirtualDiskRoots("12:/data/disk12, 0:/x, bad, 15:/data/disk15")
	if len(got) != 2 || got[12] == "" || got[15] == "" {
		t.Fatalf("roots_n=%d id12=%t id15=%t", len(got), got[12] != "", got[15] != "")
	}
	if ParseVirtualDiskRoots("") != nil && len(ParseVirtualDiskRoots("")) != 0 {
		t.Fatal("empty allowlist")
	}
}

func TestClassifyStudy_KDL(t *testing.T) {
	kind, title := classifyStudy("КДЛ (Результат исследования).pdf", "")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("%s %s", kind, title)
	}
}

func TestStudiesByPatient_SameDayOrdinalDescriptions(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	day := time.Date(2024, 6, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(sqlmock.NewRows([]string{"ID", "NAME", "EXT", "DISK", "CONSULT", "CREATED", "FOLDER"}).
		AddRow(int64(11), "ЭКГ a.pdf", "pdf", int64(12), day, nil, "").
		AddRow(int64(12), "ЭКГ b.pdf", "pdf", int64(12), day, nil, "").
		AddRow(int64(13), "КДЛ c.pdf", "pdf", int64(12), day, nil, ""))
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: root}}
	got, err := r.StudiesByPatient(context.Background(), 7)
	if err != nil {
		t.Fatal("study_read")
	}
	if len(got) != 3 {
		t.Fatalf("n=%d", len(got))
	}
	if got[0].Kind != "ecg" || strings.Contains(got[0].Description, " · ") {
		t.Fatal("first same-day ecg keeps base description")
	}
	if got[1].Kind != "ecg" || !strings.HasSuffix(got[1].Description, " · 2") {
		t.Fatal("second same-day ecg needs ordinal")
	}
	if got[2].Kind != "lab" || strings.Contains(got[2].Description, " · ") {
		t.Fatal("different kind same day must not get ordinal")
	}
}

func TestClassifyStudy_TokenBoundariesAndPriority(t *testing.T) {
	cases := []struct {
		doc      string
		catalog  string
		wantKind string
	}{
		{"кт грудной клетки", "", "ct"},
		{"КТ", "", "ct"},
		{"мрт головного", "", "mri"},
		{"узи органов", "", "uzi"},
		{"холтер суточный", "", "holter"},
		{"эхокг", "", "echo"},
		{"электрокардиография", "", "ecg"}, // must not become ct via substring "кт"
		{"пакет документов", "", "study"},
		{"факт осмотра", "", "study"},
		{"неизвестный тип", "", "study"},
	}
	for i, tc := range cases {
		kind, _ := classifyStudy(tc.doc, tc.catalog)
		if kind != tc.wantKind {
			t.Fatalf("case %d kind=%s", i, kind)
		}
	}
}

func TestClassifyStudy_DocAndCatalogSeparate(t *testing.T) {
	cases := []struct {
		name      string
		doc       string
		catalog   string
		wantKind  string
		wantTitle string
	}{
		{
			name: "doc_conflict_neutral",
			doc:  "ФГДС и спирометрия", catalog: "",
			wantKind: "study", wantTitle: "Обследование",
		},
		{
			name: "doc_dual_tokens_neutral",
			doc:  "УЗИ КТ", catalog: "",
			wantKind: "study", wantTitle: "Обследование",
		},
		{
			name: "catalog_conflict_neutral",
			doc:  "результат.pdf", catalog: "лабораторный рентген",
			wantKind: "study", wantTitle: "Обследование",
		},
		{
			name: "doc_wins_over_conflicting_catalog",
			doc:  "КДЛ результат.pdf", catalog: "рентген папка",
			wantKind: "lab", wantTitle: "КДЛ (Результат исследования)",
		},
		{
			name: "catalog_only_when_doc_empty",
			doc:  "результат.pdf", catalog: "ультразвуковые исследования",
			wantKind: "uzi", wantTitle: "УЗИ",
		},
		{
			name: "no_merge_across_args",
			// Concatenation would invent a dual hit; separate args stay neutral only if one side conflicts.
			doc: "результат.pdf", catalog: "лабораторный",
			wantKind: "lab", wantTitle: "КДЛ (Результат исследования)",
		},
		{
			name: "doc_ambiguous_ignores_catalog",
			doc:  "УЗИ и КТ", catalog: "ультразвуковые исследования",
			wantKind: "study", wantTitle: "Обследование",
		},
	}
	for i, tc := range cases {
		kind, title := classifyStudy(tc.doc, tc.catalog)
		if kind != tc.wantKind || title != tc.wantTitle {
			t.Fatalf("check=%d class=%s kind=%s title=%s", i+1, tc.name, kind, title)
		}
	}
}

func TestStudyListAvailability_UnavailableRootNotUnknown(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	missing := filepath.Join(t.TempDir(), "absent-root")
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(
		sqlmock.NewRows([]string{"ID", "NAME", "EXT", "DISK", "CONSULT", "CREATED", "FOLDER"}).
			AddRow(int64(4), "ЭКГ.pdf", "pdf", int64(12), time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), nil, "").
			AddRow(int64(5), "КДЛ.pdf", "pdf", int64(12), time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC), nil, ""),
	)
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: missing}}
	got, err := r.StudiesByPatient(context.Background(), 7)
	if err != nil {
		t.Fatal("study_read")
	}
	if len(got) != 2 {
		t.Fatalf("n=%d", len(got))
	}
	for i, s := range got {
		if s.Availability != StudyUnavailable {
			t.Fatalf("availability_check=%d got=%s", i+1, s.Availability)
		}
	}
}

func TestNormalizeStudyDateTime_MidnightAndFirstMinute(t *testing.T) {
	midnight := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	got := normalizeStudyDateTime(midnight)
	if got == nil || StudyDateHasClock(*got) {
		t.Fatal("midnight_check=1")
	}
	firstMin := time.Date(2024, 6, 1, 0, 1, 0, 0, time.UTC)
	got = normalizeStudyDateTime(firstMin)
	if got == nil || !StudyDateHasClock(*got) || got.Minute() != 1 {
		t.Fatal("first_minute_check=2")
	}
	if normalizeStudyDateTime(time.Date(1500, 1, 1, 12, 0, 0, 0, time.UTC)) != nil {
		t.Fatal("year_low_check=3")
	}
	afternoon := time.Date(2024, 6, 1, 14, 30, 0, 0, time.UTC)
	got = normalizeStudyDateTime(afternoon)
	if got == nil || !StudyDateHasClock(*got) || got.Hour() != 14 {
		t.Fatal("afternoon_check=4")
	}
}

func TestDisambiguateSameDayStudyDescriptions(t *testing.T) {
	day := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	studies := []Study{
		{Kind: "ecg", Description: "ЭКГ", StudyDate: &day},
		{Kind: "ecg", Description: "ЭКГ", StudyDate: &day},
		{Kind: "lab", Description: "КДЛ (Результат исследования)", StudyDate: &day},
		{Kind: "ecg", Description: "ЭКГ", StudyDate: nil},
	}
	disambiguateSameDayStudyDescriptions(studies)
	if studies[0].Description != "ЭКГ" {
		t.Fatal("first same-day keeps base")
	}
	if !strings.HasSuffix(studies[1].Description, " · 2") {
		t.Fatal("second same-day needs ordinal")
	}
	if strings.Contains(studies[2].Description, " · ") {
		t.Fatal("different kind must not get ordinal")
	}
	if strings.Contains(studies[3].Description, " · ") {
		t.Fatal("nil-date singleton must not get ordinal")
	}
}

func TestClassifyStudy_EMRCuesAndPathFolder(t *testing.T) {
	kind, title := classifyStudy("КДЛ (Результат исследования)", `2024-08\12\`)
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=1 kind=%s", kind)
	}
	kind, title = classifyStudy("opaque-guid", `2024-08\12\`)
	if kind != "study" || title != "Обследование" {
		t.Fatalf("check=2 kind=%s", kind)
	}
	// Medialog catalog label from RUBRICS.Name (not path-shaped FOLDER).
	kind, title = classifyStudy("ab12cd34.pdf", "Лаборатория")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=2b rubric_catalog kind=%s title_empty=%t", kind, title == "")
	}
	kind, title = classifyStudy("результат лаб..pdf", "")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=3 kind=%s", kind)
	}
	kind, title = classifyStudy("результат.pdf", "лабораторный")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=4 kind=%s", kind)
	}
	kind, title = classifyStudy("результат исследования.pdf", "")
	if kind != "study" || title != "Обследование" {
		t.Fatalf("check=5 bare_result kind=%s", kind)
	}
	kind, title = classifyStudy("ЭКГ результат исследования.pdf", "")
	if kind != "ecg" {
		t.Fatalf("check=6 nonlab_result kind=%s", kind)
	}
	kind, title = classifyStudy("УЗИ результат исследования.pdf", "")
	if kind != "uzi" {
		t.Fatalf("check=7 nonlab_result kind=%s", kind)
	}
	// Latin RUBRICS.Name tokens.
	kind, title = classifyStudy("opaque-guid.pdf", "Lab")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=8 latin_lab kind=%s", kind)
	}
	kind, title = classifyStudy("opaque-guid.pdf", "KDL")
	if kind != "lab" || title != "КДЛ (Результат исследования)" {
		t.Fatalf("check=9 latin_kdl kind=%s", kind)
	}
	// Missing catalog row (LEFT JOIN miss) → empty catalog, opaque stays neutral.
	kind, title = classifyStudy("opaque-guid.pdf", "")
	if kind != "study" || title != "Обследование" {
		t.Fatalf("check=10 missing_catalog kind=%s", kind)
	}
	// Titles must stay human labels — no path/file technical fragments.
	for i, tc := range []struct{ doc, catalog string }{
		{"ab12cd34.pdf", "Лаборатория"},
		{"x.y.z", "lab"},
		{`2024-08\12\file.pdf`, "KDL"},
	} {
		_, title = classifyStudy(tc.doc, tc.catalog)
		if strings.Contains(title, ".pdf") || strings.Contains(title, `\`) || strings.Contains(title, "/") {
			t.Fatalf("check=11 tech_leak=%d", i+1)
		}
	}
}

func TestImagesHasRubricsCatalog_RequiresNameColumn(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	cols := map[string]string{"RUBRICS_ID": "int", "IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar", "PUBLISHED": "bit"}

	mock.ExpectQuery(`(?s)sys\.columns[\s\S]*dbo\.RUBRICS`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	if !imagesHasRubricsCatalog(context.Background(), db, cols) {
		t.Fatal("check=1 complete_rubrics")
	}

	mock.ExpectQuery(`(?s)sys\.columns[\s\S]*dbo\.RUBRICS`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
	if imagesHasRubricsCatalog(context.Background(), db, cols) {
		t.Fatal("check=2 incomplete_rubrics")
	}

	if imagesHasRubricsCatalog(context.Background(), db, map[string]string{"IMAGES_ID": "int"}) {
		t.Fatal("check=3 missing_rubrics_id_on_images")
	}
	if imagesHasRubricsCatalog(context.Background(), nil, cols) {
		t.Fatal("check=4 nil_db")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal("check=5 expectations")
	}
}

func TestBuildStudySQL_IncompleteRubricsFallsBackToFolder(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)sys\.columns[\s\S]*dbo\.RUBRICS`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
	plan, ok := buildStudySQL(context.Background(), db, map[string]string{
		"IMAGES_ID": "int", "PATIENTS_ID": "int", "FILENAME": "varchar", "FOLDER": "varchar",
		"RUBRICS_ID": "int", "PUBLISHED": "bit", "VIRTUAL_DISKS_ID": "int",
	})
	if !ok || plan.mode != studyModeFile {
		t.Fatal("check=1 plan")
	}
	if strings.Contains(plan.list, "RUBRICS") || strings.Contains(plan.list, "r.Name") {
		t.Fatal("check=2 incomplete_must_skip_join")
	}
	if !strings.Contains(plan.list, "FOLDER") {
		t.Fatal("check=3 folder_fallback")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal("check=4 expectations")
	}
}

func TestStudiesByPatient_CatalogLabNoTechInLabels(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal("mock_init")
	}
	defer db.Close()
	day := time.Date(2024, 6, 1, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	mock.ExpectQuery(`(?s)FROM dbo\.IMAGES[\s\S]*PATIENTS_ID = @pid`).WillReturnRows(sqlmock.NewRows([]string{"ID", "NAME", "EXT", "DISK", "CONSULT", "CREATED", "FOLDER"}).
		AddRow(int64(21), "opaque-a.pdf", "pdf", int64(12), day, nil, "Лаборатория").
		AddRow(int64(22), "opaque-b.pdf", "pdf", int64(12), day, nil, "lab").
		AddRow(int64(23), "opaque-c.pdf", "pdf", int64(12), day, nil, ""))
	r := &MeRepo{db: db, diskRoots: map[int64]string{12: root}}
	got, err := r.StudiesByPatient(context.Background(), 7)
	if err != nil {
		t.Fatal("study_read")
	}
	if len(got) != 3 {
		t.Fatalf("n=%d", len(got))
	}
	if got[0].Kind != "lab" || got[1].Kind != "lab" || got[2].Kind != "study" {
		t.Fatalf("kinds=%s/%s/%s", got[0].Kind, got[1].Kind, got[2].Kind)
	}
	// Two same-kind lab rows same day → ordinal on the second; no technical fragments in labels.
	if strings.Contains(got[0].Description, " · ") {
		t.Fatal("first_lab_base")
	}
	if !strings.HasSuffix(got[1].Description, " · 2") {
		t.Fatal("second_lab_ordinal")
	}
	for i, s := range got {
		if strings.Contains(s.Title, ".pdf") || strings.Contains(s.Description, ".pdf") ||
			strings.Contains(s.Title, "opaque") || strings.Contains(s.Description, "opaque") {
			t.Fatalf("tech_in_label=%d", i+1)
		}
	}
}

func TestAssembleVisitSections_SkipsEmpty(t *testing.T) {
	got := assembleVisitSections(visitProtocolTexts{
		Complaints:    "боль",
		TreatmentPlan: "постельный",
		FollowUp:      "через 2 недели",
	})
	if len(got) != 3 {
		t.Fatalf("sections_n=%d", len(got))
	}
	keysOK := got[0].Key == "complaints" && got[1].Key == "treatment_plan" && got[2].Key == "follow_up"
	if !keysOK {
		t.Fatalf("keys_ok=%t", keysOK)
	}
}
