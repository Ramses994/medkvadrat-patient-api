package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ErrStudyNotFound means the attachment is missing, empty, or not owned by the patient.
var ErrStudyNotFound = errors.New("study not found")

// ErrStudyUnavailable means metadata is visible but bytes cannot be read safely
// (no allowlisted virtual-disk root, or the file cannot be opened without leaking details).
var ErrStudyUnavailable = errors.New("study unavailable")

const studyPDFMaxBytes = 12 << 20

// File-based Medialog IMAGES (FileName + VIRTUAL_DISKS_ID), no IMAGE/NAME/EXT columns.
// Date_Consultation is the consultation/study date; KRN_CREATE_DATE is the fallback.
const studyListSQLFile = `
SELECT TOP 2000
  im.Images_ID,
  ISNULL(CAST(im.FileName AS varchar(200)), ''),
  CASE
    WHEN LOWER(ISNULL(im.FileName, '')) LIKE '%.pdf' THEN 'pdf'
    WHEN CHARINDEX('.', ISNULL(im.FileName, '')) = 0 AND LEN(LTRIM(RTRIM(ISNULL(im.FileName, '')))) > 0 THEN 'pdf'
    ELSE ''
  END,
  ISNULL(im.VIRTUAL_DISKS_ID, 0),
  im.Date_Consultation,
  im.KRN_CREATE_DATE,
  ISNULL(CAST(im.FOLDER AS varchar(400)), '')
FROM dbo.IMAGES im
WHERE im.PATIENTS_ID = @pid
  AND ISNULL(im.PUBLISHED, 0) = 1
  AND ISNULL(im.ExternalFile, 0) = 0
  AND (
    LOWER(ISNULL(im.FileName, '')) LIKE '%.pdf'
    OR (
      CHARINDEX('.', ISNULL(im.FileName, '')) = 0
      AND LEN(LTRIM(RTRIM(ISNULL(im.FileName, '')))) > 0
    )
  )
ORDER BY COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) DESC, im.Images_ID DESC`

// studyListSQLFileRubric uses RUBRICS.Name as the EMR catalog label (FOLDER stays path-only for open).
const studyListSQLFileRubric = `
SELECT TOP 2000
  im.Images_ID,
  ISNULL(CAST(im.FileName AS varchar(200)), ''),
  CASE
    WHEN LOWER(ISNULL(im.FileName, '')) LIKE '%.pdf' THEN 'pdf'
    WHEN CHARINDEX('.', ISNULL(im.FileName, '')) = 0 AND LEN(LTRIM(RTRIM(ISNULL(im.FileName, '')))) > 0 THEN 'pdf'
    ELSE ''
  END,
  ISNULL(im.VIRTUAL_DISKS_ID, 0),
  im.Date_Consultation,
  im.KRN_CREATE_DATE,
  ISNULL(CAST(r.Name AS varchar(400)), '')
FROM dbo.IMAGES im
LEFT JOIN dbo.RUBRICS r ON r.Rubrics_ID = im.Rubrics_ID
WHERE im.PATIENTS_ID = @pid
  AND ISNULL(im.PUBLISHED, 0) = 1
  AND ISNULL(im.ExternalFile, 0) = 0
  AND (
    LOWER(ISNULL(im.FileName, '')) LIKE '%.pdf'
    OR (
      CHARINDEX('.', ISNULL(im.FileName, '')) = 0
      AND LEN(LTRIM(RTRIM(ISNULL(im.FileName, '')))) > 0
    )
  )
ORDER BY COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) DESC, im.Images_ID DESC`

const studyMetaSQLFile = `
SELECT
  ISNULL(CAST(FileName AS varchar(200)), ''),
  ISNULL(VIRTUAL_DISKS_ID, 0),
  CAST(ISNULL(ExternalFile, 0) AS int),
  CAST(ISNULL(PUBLISHED, 0) AS int)
FROM dbo.IMAGES
WHERE Images_ID = @id
  AND PATIENTS_ID = @pid`

// studyMetaSQLFileWithFolder prepends IMAGES.FOLDER to FileName for on-disk relative paths.
// Medialog stores basenames in FileName and the YYYY-MM\<patient>\ prefix in FOLDER.
const studyMetaSQLFileWithFolder = `
SELECT
  ISNULL(CAST(FOLDER AS varchar(400)), '') + ISNULL(CAST(FileName AS varchar(200)), ''),
  ISNULL(VIRTUAL_DISKS_ID, 0),
  CAST(ISNULL(ExternalFile, 0) AS int),
  CAST(ISNULL(PUBLISHED, 0) AS int)
FROM dbo.IMAGES
WHERE Images_ID = @id
  AND PATIENTS_ID = @pid`

// Classic blob schema kept for older catalogs that still expose IMAGE/NAME/EXT.
const studyListSQLBlob = `
SELECT TOP 2000
  IMAGES_ID,
  ISNULL(CAST(NAME AS varchar(200)), ''),
  CASE
    WHEN SUBSTRING(IMAGE, 1, 5) = 0x255044462D THEN 'pdf'
    ELSE ISNULL(CAST(EXT AS varchar(16)), '')
  END,
  CAST(0 AS int),
  CAST(NULL AS datetime),
  CAST(NULL AS datetime)
FROM dbo.IMAGES
WHERE PATIENTS_ID = @pid
  AND ISNULL(PUBLISHED, 0) = 1
  AND ISNULL(ExternalFile, 0) = 0
  AND (
    LOWER(REPLACE(LTRIM(RTRIM(ISNULL(EXT, ''))), '.', '')) = 'pdf'
    OR LOWER(ISNULL(NAME, '')) LIKE '%.pdf'
    OR SUBSTRING(IMAGE, 1, 5) = 0x255044462D
  )
ORDER BY IMAGES_ID DESC`

const studyPDFSQLBlob = `
SELECT CASE
  WHEN DATALENGTH(IMAGE) BETWEEN 1 AND @max THEN IMAGE
  ELSE NULL
END
FROM dbo.IMAGES
WHERE IMAGES_ID = @id
  AND PATIENTS_ID = @pid
  AND ISNULL(PUBLISHED, 0) = 1
  AND ISNULL(ExternalFile, 0) = 0`

type studyMode int

const (
	studyModeUnavailable studyMode = iota
	studyModeBlob
	studyModeFile
)

type studySQL struct {
	list string
	pdf  string // blob read; empty for file mode
	meta string // file-mode metadata
	mode studyMode
}

func defaultStudySQLFile() studySQL {
	return studySQL{list: studyListSQLFile, meta: studyMetaSQLFile, mode: studyModeFile}
}

func defaultStudySQLBlob() studySQL {
	return studySQL{list: studyListSQLBlob, pdf: studyPDFSQLBlob, mode: studyModeBlob}
}

// StudyAvailability is a confirmed list-time availability state (no PDF body read).
const (
	StudyAvailable   = "available"
	StudyUnavailable = "unavailable"
	StudyUnknown     = "unknown"
)

// Study is a patient-owned PDF attachment. Title/Description are fixed labels, never filenames.
type Study struct {
	ID           int64
	Kind         string
	Title        string
	StudyDate    *time.Time // calendar date; nil when MIS has none
	Description  string
	Availability string
}

// StudiesByPatient lists PDF attachments owned by patientID (read-only).
func (r *MeRepo) StudiesByPatient(ctx context.Context, patientID int64) ([]Study, error) {
	return r.studiesByPatient(ctx, patientID, time.Time{}, time.Time{})
}

// StudiesByPatientRange lists published PDFs in the half-open interval [from, toExclusive).
func (r *MeRepo) StudiesByPatientRange(ctx context.Context, patientID int64, from, toExclusive time.Time) ([]Study, error) {
	return r.studiesByPatient(ctx, patientID, from, toExclusive)
}

func studyListRangeSQL(list string) string {
	expr := "COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE)"
	if i := strings.Index(list, "ORDER BY COALESCE("); i >= 0 {
		rest := list[i+len("ORDER BY "):]
		if j := strings.Index(rest, ") DESC"); j >= 0 {
			expr = rest[:j+1]
		}
	}
	clause := `
  AND ` + expr + ` >= CONVERT(datetime, @from, 23)
  AND ` + expr + ` < CONVERT(datetime, @to, 23)
`
	if strings.Contains(list, "FROM dbo.IMAGES im") {
		return strings.Replace(list, "ORDER BY", clause+"ORDER BY", 1)
	}
	return list
}

func (r *MeRepo) studiesByPatient(ctx context.Context, patientID int64, from, toExclusive time.Time) ([]Study, error) {
	if patientID <= 0 {
		return nil, ErrStudyNotFound
	}
	plan, err := loadStudySQL(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	listSQL := plan.list
	args := []any{sql.Named("pid", patientID)}
	if !from.IsZero() && !toExclusive.IsZero() && plan.mode == studyModeFile {
		listSQL = studyListRangeSQL(plan.list)
		args = append(args, sql.Named("from", from.Format("2006-01-02")), sql.Named("to", toExclusive.Format("2006-01-02")))
	}
	rows, err := r.db.QueryContext(ctx, listSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	defer rows.Close()
	out := make([]Study, 0)
	rootOK := map[int64]bool{} // per-list cache of disk root readability
	for rows.Next() {
		var id, diskID int64
		var name, ext, folder string
		var consult, created sql.NullTime
		if plan.mode == studyModeFile {
			if err := rows.Scan(&id, &name, &ext, &diskID, &consult, &created, &folder); err != nil {
				return nil, fmt.Errorf("visit studies: %w", err)
			}
		} else {
			if err := rows.Scan(&id, &name, &ext, &diskID, &consult, &created); err != nil {
				return nil, fmt.Errorf("visit studies: %w", err)
			}
		}
		if id <= 0 || !looksPDF(name, ext) {
			continue
		}
		// Document (FileName) and catalog (FOLDER) stay separate — never concatenated before classify.
		kind, title := classifyStudy(name, folder)
		out = append(out, Study{
			ID:           id,
			Kind:         kind,
			Title:        title,
			StudyDate:    pickStudyDate(consult, created),
			Description:  studyDescription(kind),
			Availability: r.studyListAvailability(plan.mode, diskID, rootOK),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	disambiguateSameDayStudyDescriptions(out)
	return out, nil
}

func pickStudyDate(consult, created sql.NullTime) *time.Time {
	src := consult
	if !src.Valid {
		src = created
	}
	if !src.Valid {
		return nil
	}
	return normalizeStudyDateTime(src.Time)
}

// normalizeStudyDateTime keeps a real MIS clock when present.
// Exactly 00:00:00 is date-without-time; 00:01:00 and later keep HH:MM:SS.
// Years outside 1800–2200 are rejected (nil).
func normalizeStudyDateTime(t time.Time) *time.Time {
	y, m, d := t.Date()
	if y < 1800 || y > 2200 {
		return nil
	}
	h, min, sec := t.Clock()
	if h == 0 && min == 0 && sec == 0 && t.Nanosecond() == 0 {
		out := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return &out
	}
	out := time.Date(y, m, d, h, min, sec, 0, time.UTC)
	return &out
}

// StudyDateHasClock reports whether t carries a non-midnight wall clock.
// Shared with the handler formatter so API and Web agree on midnight vs 00:01.
func StudyDateHasClock(t time.Time) bool {
	return !(t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0)
}

func studyDescription(kind string) string {
	switch kind {
	case "ecg":
		return "ЭКГ"
	case "lab":
		return "КДЛ (Результат исследования)"
	case "uzi":
		return "УЗИ"
	case "xray":
		return "Рентген"
	case "ct":
		return "КТ"
	case "mri":
		return "МРТ"
	case "holter":
		return "Холтер"
	case "echo":
		return "ЭхоКГ"
	case "endo":
		return "Эндоскопия"
	case "spiro":
		return "Спирометрия"
	case "mmg":
		return "Маммография"
	default:
		return "Обследование"
	}
}

func disambiguateSameDayStudyDescriptions(studies []Study) {
	type key struct {
		kind string
		day  string
	}
	counts := map[key]int{}
	seen := map[key]int{}
	for _, s := range studies {
		counts[key{s.Kind, studyDayKey(s.StudyDate)}]++
	}
	for i := range studies {
		k := key{studies[i].Kind, studyDayKey(studies[i].StudyDate)}
		if counts[k] < 2 {
			continue
		}
		seen[k]++
		n := seen[k]
		if n == 1 {
			continue
		}
		studies[i].Description = studies[i].Description + " · " + strconv.Itoa(n)
	}
}

func studyDayKey(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func (r *MeRepo) studyListAvailability(mode studyMode, diskID int64, rootOK map[int64]bool) string {
	switch mode {
	case studyModeBlob:
		// Blob rows in the published list are readable without a virtual-disk root.
		return StudyAvailable
	case studyModeFile:
		if rootOK != nil {
			if ok, seen := rootOK[diskID]; seen {
				if !ok {
					return StudyUnavailable
				}
				return StudyUnknown
			}
		}
		root, mapped := r.diskRoot(diskID)
		ok := false
		if mapped {
			if _, err := os.Stat(root); err == nil {
				ok = true
			}
		}
		if rootOK != nil {
			rootOK[diskID] = ok
		}
		if !ok {
			// Missing allowlist entry or unreadable mount → unavailable (never unknown).
			return StudyUnavailable
		}
		// Root exists; concrete file is not probed on the list path.
		return StudyUnknown
	default:
		return StudyUnknown
	}
}

// StudyPDF returns PDF bytes for one attachment owned by patientID.
// A missing, empty, oversized, or non-PDF payload is ErrStudyNotFound.
// When the stand has no allowlisted virtual-disk root, file-mode reads return ErrStudyUnavailable.
func (r *MeRepo) StudyPDF(ctx context.Context, patientID, studyID int64) ([]byte, error) {
	if patientID <= 0 || studyID <= 0 {
		return nil, ErrStudyNotFound
	}
	plan, err := loadStudySQL(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("visit study pdf: %w", err)
	}
	switch plan.mode {
	case studyModeBlob:
		return r.studyPDFBlob(ctx, plan, patientID, studyID)
	case studyModeFile:
		return r.studyPDFFile(ctx, plan, patientID, studyID)
	default:
		return nil, ErrStudyNotFound
	}
}

func (r *MeRepo) studyPDFBlob(ctx context.Context, plan studySQL, patientID, studyID int64) ([]byte, error) {
	var blob []byte
	err := r.db.QueryRowContext(ctx, plan.pdf,
		sql.Named("max", studyPDFMaxBytes),
		sql.Named("id", studyID),
		sql.Named("pid", patientID),
	).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrStudyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("visit study pdf: %w", err)
	}
	if !bytesLookLikePDF(blob) {
		return nil, ErrStudyNotFound
	}
	return blob, nil
}

func (r *MeRepo) studyPDFFile(ctx context.Context, plan studySQL, patientID, studyID int64) ([]byte, error) {
	var name string
	var diskID int64
	var external, published bitInt
	err := r.db.QueryRowContext(ctx, plan.meta,
		sql.Named("id", studyID),
		sql.Named("pid", patientID),
	).Scan(&name, &diskID, &external, &published)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrStudyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("visit study pdf: %w", err)
	}
	baseName := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, `/`))
	if published != 1 || external != 0 {
		return nil, ErrStudyNotFound
	}
	// Extensionless published rows are allowed through; bytesLookLikePDF rejects non-PDF.
	if !looksPDF(baseName, filepathExt(baseName)) && strings.Contains(baseName, ".") {
		return nil, ErrStudyNotFound
	}
	root, ok := r.diskRoot(diskID)
	if !ok {
		return nil, ErrStudyUnavailable
	}
	// Storage down / mount missing → 503, never a false 404 for a missing host root.
	if _, err := os.Stat(root); err != nil {
		return nil, ErrStudyUnavailable
	}
	rel, ok := studyRelPath(name)
	if !ok {
		return nil, ErrStudyNotFound
	}
	return readStudyPDFUnderRoot(root, rel)
}

// studyRelPath keeps the MIS relative path (including subdirs), rejecting absolute
// paths, empty names, and any component that escapes the allowlisted root.
// Paths are never logged by callers.
func studyRelPath(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	// Normalize separators so Windows-style paths fail closed on Linux CI too.
	normalized := strings.ReplaceAll(name, `\`, `/`)
	if strings.HasPrefix(normalized, "/") || strings.HasPrefix(normalized, "//") {
		return "", false
	}
	if len(normalized) >= 2 && normalized[1] == ':' {
		c := normalized[0]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			return "", false
		}
	}
	cleaned := filepath.Clean(filepath.FromSlash(normalized))
	if cleaned == "." || cleaned == ".." {
		return "", false
	}
	if filepath.IsAbs(cleaned) {
		return "", false
	}
	if vol := filepath.VolumeName(cleaned); vol != "" {
		return "", false
	}
	if strings.HasPrefix(cleaned, string(filepath.Separator)) {
		return "", false
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false
	}
	return cleaned, true
}

// readStudyPDFUnderRoot opens rel via os.Root (no Join/ReadFile of a host path),
// requires a regular file, and caps the read at studyPDFMaxBytes+1.
func readStudyPDFUnderRoot(root, rel string) ([]byte, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, ErrStudyUnavailable
	}
	defer dir.Close()

	f, err := openStudyInRoot(dir, rel)
	if err != nil {
		return nil, mapStudyOpenError(err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, ErrStudyUnavailable
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil, ErrStudyNotFound
	}
	blob, err := io.ReadAll(io.LimitReader(f, int64(studyPDFMaxBytes)+1))
	if err != nil {
		return nil, ErrStudyUnavailable
	}
	if len(blob) == 0 || len(blob) > studyPDFMaxBytes {
		return nil, ErrStudyNotFound
	}
	if !bytesLookLikePDF(blob) {
		return nil, ErrStudyNotFound
	}
	return blob, nil
}

// mapStudyOpenError keeps 404 for missing/policy misses and 503 for access/storage failures.
// Paths and raw errors are never returned to callers.
func mapStudyOpenError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, os.ErrNotExist):
		return ErrStudyNotFound
	case isPathEscapes(err):
		return ErrStudyNotFound
	case errors.Is(err, fs.ErrPermission), errors.Is(err, os.ErrPermission):
		return ErrStudyUnavailable
	default:
		return ErrStudyUnavailable
	}
}

// isPathEscapes detects os.Root escape failures. ErrPathEscapes is not exported from package os.
func isPathEscapes(err error) bool {
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err.Error() == "path escapes from parent"
	}
	return false
}

func (r *MeRepo) diskRoot(diskID int64) (string, bool) {
	if r == nil || diskID <= 0 || len(r.diskRoots) == 0 {
		return "", false
	}
	root, ok := r.diskRoots[diskID]
	if !ok || strings.TrimSpace(root) == "" {
		return "", false
	}
	return root, true
}

func filepathExt(name string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(strings.TrimSpace(name))), ".")
	return ext
}

func looksPDF(name, ext string) bool {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "pdf" {
		return true
	}
	base := strings.TrimSpace(name)
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".pdf") {
		return true
	}
	// Medialog often stores published PDFs as extensionless FileName; magic is checked on open.
	baseName := filepath.Base(strings.ReplaceAll(base, `\`, `/`))
	return baseName != "" && !strings.Contains(baseName, ".")
}

type studyClassHit struct {
	kind  string
	title string
}

// classifyStudy scores document (FileName) and catalog independently.
// Unique document wins; otherwise unique catalog; credible conflicts → neutral.
// Path-shaped FOLDER (YYYY-MM\<patient>\) is storage layout, not a catalog label.
func classifyStudy(doc, catalog string) (kind, title string) {
	docs := collectDocumentStudyHits(doc)
	if hit, ok := uniqueStudyClass(docs); ok {
		return hit.kind, hit.title
	}
	if len(docs) > 1 {
		return "study", "Обследование"
	}
	cats := collectCatalogStudyHits(catalog)
	if hit, ok := uniqueStudyClass(cats); ok {
		return hit.kind, hit.title
	}
	return "study", "Обследование"
}

func collectDocumentStudyHits(name string) []studyClassHit {
	n := strings.ToLower(foldYo(name))
	toks := studyNameTokens(n)
	var docs []studyClassHit
	if strings.Contains(n, "холтер") || strings.Contains(n, "holter") {
		docs = append(docs, studyClassHit{"holter", "Холтер"})
	}
	if strings.Contains(n, "эхокг") || strings.Contains(n, "эхо-кг") || strings.Contains(n, "echocardi") {
		docs = append(docs, studyClassHit{"echo", "ЭхоКГ"})
	}
	if hasStudyToken(toks, "экг") || hasStudyToken(toks, "ecg") || strings.Contains(n, "электрокард") {
		docs = append(docs, studyClassHit{"ecg", "ЭКГ"})
	}
	// Lab requires a specific EMR cue (КДЛ/ПЦР/лаб./лаборатор/анализ) — not a bare «результат исследования».
	if hasStudyToken(toks, "кдл") || hasStudyToken(toks, "kdl") || hasStudyToken(toks, "пцр") ||
		hasStudyToken(toks, "лаб") || strings.Contains(n, "лаборатор") || strings.Contains(n, "анализ") {
		docs = append(docs, studyClassHit{"lab", "КДЛ (Результат исследования)"})
	}
	if hasStudyToken(toks, "узи") {
		docs = append(docs, studyClassHit{"uzi", "УЗИ"})
	}
	if strings.Contains(n, "маммо") || hasStudyToken(toks, "ммг") {
		docs = append(docs, studyClassHit{"mmg", "Маммография"})
	}
	if hasStudyToken(toks, "мрт") || hasStudyToken(toks, "mri") {
		docs = append(docs, studyClassHit{"mri", "МРТ"})
	}
	if hasStudyToken(toks, "кт") || hasStudyToken(toks, "ct") {
		docs = append(docs, studyClassHit{"ct", "КТ"})
	}
	if hasStudyToken(toks, "rg") || strings.Contains(n, "рентген") || strings.Contains(n, "флюор") {
		docs = append(docs, studyClassHit{"xray", "Рентген"})
	}
	if strings.Contains(n, "фгдс") || strings.Contains(n, "эндоскоп") || strings.Contains(n, "колоноскоп") {
		docs = append(docs, studyClassHit{"endo", "Эндоскопия"})
	}
	if strings.Contains(n, "спиро") {
		docs = append(docs, studyClassHit{"spiro", "Спирометрия"})
	}
	return docs
}

// studyCatalogLabel returns catalog text only when it is a human type label.
// Medialog FOLDER is usually a storage prefix like YYYY-MM\<id>\ — skip those.
func studyCatalogLabel(raw string) string {
	n := strings.TrimSpace(raw)
	if n == "" {
		return ""
	}
	if strings.ContainsAny(n, `/\`) {
		return ""
	}
	lower := strings.ToLower(foldYo(n))
	if len(lower) >= 7 && lower[4] == '-' && unicode.IsDigit(rune(lower[0])) {
		// YYYY-MM… without separators still looks like a path stem.
		return ""
	}
	return n
}

func collectCatalogStudyHits(name string) []studyClassHit {
	n := strings.ToLower(foldYo(studyCatalogLabel(name)))
	if n == "" {
		return nil
	}
	toks := studyNameTokens(n)
	var cats []studyClassHit
	// Russian cues plus latin RUBRICS labels (lab / kdl) as whole tokens.
	if strings.Contains(n, "лаб") || strings.Contains(n, "анализ") || strings.Contains(n, "кдл") ||
		hasStudyToken(toks, "lab") || hasStudyToken(toks, "kdl") {
		cats = append(cats, studyClassHit{"lab", "КДЛ (Результат исследования)"})
	}
	if strings.Contains(n, "ультраз") {
		cats = append(cats, studyClassHit{"uzi", "УЗИ"})
	}
	if strings.Contains(n, "флюор") || strings.Contains(n, "рентген") {
		cats = append(cats, studyClassHit{"xray", "Рентген"})
	}
	if strings.Contains(n, "компьютерн") {
		cats = append(cats, studyClassHit{"ct", "КТ"})
	}
	if strings.Contains(n, "эндоскоп") || strings.Contains(n, "колоноскоп") {
		cats = append(cats, studyClassHit{"endo", "Эндоскопия"})
	}
	return cats
}

func uniqueStudyClass(hits []studyClassHit) (studyClassHit, bool) {
	if len(hits) == 0 {
		return studyClassHit{}, false
	}
	first := hits[0]
	for i := 1; i < len(hits); i++ {
		if hits[i].kind != first.kind {
			return studyClassHit{}, false
		}
	}
	return first, true
}

func studyNameTokens(n string) []string {
	fields := strings.FieldsFunc(n, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func hasStudyToken(toks []string, want string) bool {
	want = foldYo(strings.ToLower(want))
	for _, t := range toks {
		if foldYo(t) == want {
			return true
		}
	}
	return false
}

// bytesLookLikePDF accepts only a real header "%PDF-M.m".
// A prefix such as "%PDF_NOT_A_DOCUMENT" is rejected.
func bytesLookLikePDF(b []byte) bool {
	if len(b) < 8 || string(b[:5]) != "%PDF-" {
		return false
	}
	major, minor := b[5], b[7]
	return major >= '0' && major <= '9' && b[6] == '.' && minor >= '0' && minor <= '9'
}

var (
	studySQLMu    sync.Mutex
	studySQLReady bool
	studySQLPlan  studySQL
)

// loadStudySQL reads dbo.IMAGES columns once and keeps the PDF query on columns that exist.
// Tests replace this so sqlmock sees a fixed plan.
var loadStudySQL = func(ctx context.Context, db *sql.DB) (studySQL, error) {
	studySQLMu.Lock()
	defer studySQLMu.Unlock()
	if studySQLReady {
		return studySQLPlan, nil
	}
	plan, cache := discoverStudySQL(ctx, db)
	if cache {
		studySQLPlan = plan
		studySQLReady = true
	}
	return plan, nil
}

// unavailableStudySQL matches nothing. It is used when publication cannot be
// checked, so the list and the PDF stay empty instead of failing the request.
func unavailableStudySQL() studySQL {
	return studySQL{
		list: "SELECT TOP 0 CAST(NULL AS int), CAST('' AS varchar(200)), CAST('' AS varchar(16)), CAST(0 AS int), CAST(NULL AS datetime), CAST(NULL AS datetime) WHERE 1 = 0",
		pdf:  "SELECT CAST(NULL AS varbinary(8)) WHERE 1 = 0",
		meta: "SELECT CAST('' AS varchar(200)), CAST(0 AS int), CAST(0 AS int), CAST(0 AS int) WHERE 1 = 0",
		mode: studyModeUnavailable,
	}
}

// discoverStudySQL returns whether the catalog read itself succeeded.
// A failed catalog read is not cached: the next call tries again.
func discoverStudySQL(ctx context.Context, db *sql.DB) (studySQL, bool) {
	rows, err := db.QueryContext(ctx, `
SELECT c.name, TYPE_NAME(c.system_type_id)
FROM sys.columns c
WHERE c.object_id = OBJECT_ID(N'dbo.IMAGES')`)
	if err != nil {
		return unavailableStudySQL(), false
	}
	defer rows.Close()
	cols := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return unavailableStudySQL(), false
		}
		cols[strings.ToUpper(strings.TrimSpace(name))] = strings.ToLower(strings.TrimSpace(typ))
	}
	if err := rows.Err(); err != nil {
		return unavailableStudySQL(), false
	}
	plan, ok := buildStudySQL(ctx, db, cols)
	if !ok {
		return unavailableStudySQL(), true
	}
	return plan, true
}

func imagesHasRubricsCatalog(ctx context.Context, db *sql.DB, cols map[string]string) bool {
	if _, ok := cols["RUBRICS_ID"]; !ok || db == nil {
		return false
	}
	// Require dbo.RUBRICS with join key + Name (catalog label) before enabling the JOIN plan.
	var n int
	err := db.QueryRowContext(ctx, `
SELECT CASE WHEN EXISTS (
  SELECT 1
  FROM sys.columns c
  WHERE c.object_id = OBJECT_ID(N'dbo.RUBRICS')
    AND UPPER(c.name) IN (N'RUBRICS_ID', N'NAME')
  GROUP BY c.object_id
  HAVING COUNT(DISTINCT UPPER(c.name)) = 2
) THEN 1 ELSE 0 END`).Scan(&n)
	return err == nil && n == 1
}

func buildStudySQL(ctx context.Context, db *sql.DB, cols map[string]string) (studySQL, bool) {
	if _, ok := cols["IMAGES_ID"]; !ok {
		return studySQL{}, false
	}
	if _, ok := cols["PATIENTS_ID"]; !ok {
		return studySQL{}, false
	}
	if _, ok := cols["PUBLISHED"]; !ok {
		return unavailableStudySQL(), true
	}
	_, nameOK := cols["NAME"]
	_, extOK := cols["EXT"]
	_, fileNameOK := cols["FILENAME"]
	_, folderOK := cols["FOLDER"]
	_, diskOK := cols["VIRTUAL_DISKS_ID"]
	_, externalOK := cols["EXTERNALFILE"]
	blob := ""
	for _, candidate := range []string{"IMAGE", "PICTURE", "IMAGE_DATA", "FILE_DATA", "CONTENT"} {
		switch cols[candidate] {
		case "image", "varbinary", "binary":
			blob = candidate
		}
		if blob != "" {
			break
		}
	}

	// Real Medialog stand: FileName + VIRTUAL_DISKS_ID, no IMAGE blob.
	if fileNameOK && blob == "" {
		useRubric := imagesHasRubricsCatalog(ctx, db, cols)
		list := studyListSQLFile
		if useRubric {
			list = studyListSQLFileRubric
		}
		meta := studyMetaSQLFile
		if folderOK {
			// On-disk layout is FOLDER + FileName (FOLDER already ends with separator).
			meta = studyMetaSQLFileWithFolder
		} else if !useRubric {
			list = strings.ReplaceAll(list, "ISNULL(CAST(im.FOLDER AS varchar(400)), '')", "CAST('' AS varchar(400))")
		}
		if !externalOK {
			// Same policy for list and meta: do not reference a missing column.
			list = strings.ReplaceAll(list, "AND ISNULL(im.ExternalFile, 0) = 0\n", "")
			meta = strings.ReplaceAll(meta, "CAST(ISNULL(ExternalFile, 0) AS int)", "CAST(0 AS int)")
		}
		if !diskOK {
			list = strings.ReplaceAll(list, ",\n  ISNULL(im.VIRTUAL_DISKS_ID, 0)", ",\n  CAST(0 AS int)")
			meta = strings.ReplaceAll(meta, "ISNULL(VIRTUAL_DISKS_ID, 0)", "CAST(0 AS int)")
		}
		_, consultOK := cols["DATE_CONSULTATION"]
		_, createOK := cols["KRN_CREATE_DATE"]
		consultExpr := "im.Date_Consultation"
		createExpr := "im.KRN_CREATE_DATE"
		if !consultOK {
			consultExpr = "CAST(NULL AS datetime)"
		}
		if !createOK {
			createExpr = "CAST(NULL AS datetime)"
		}
		list = strings.ReplaceAll(list, "im.Date_Consultation,\n  im.KRN_CREATE_DATE", consultExpr+",\n  "+createExpr)
		if consultOK || createOK {
			list = strings.ReplaceAll(list,
				"ORDER BY COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) DESC, im.Images_ID DESC",
				"ORDER BY COALESCE("+consultExpr+", "+createExpr+") DESC, im.Images_ID DESC",
			)
		} else {
			list = strings.ReplaceAll(list,
				"ORDER BY COALESCE(im.Date_Consultation, im.KRN_CREATE_DATE) DESC, im.Images_ID DESC",
				"ORDER BY im.Images_ID DESC",
			)
		}
		return studySQL{list: list, meta: meta, mode: studyModeFile}, true
	}

	if nameOK && extOK && blob == "IMAGE" && externalOK {
		return defaultStudySQLBlob(), true
	}

	nameExpr := "CAST('' AS varchar(200))"
	extExpr := "CAST('' AS varchar(16))"
	var preds []string
	if nameOK && extOK {
		nameExpr = "ISNULL(CAST(NAME AS varchar(200)), '')"
		extExpr = "ISNULL(CAST(EXT AS varchar(16)), '')"
		preds = append(preds,
			"LOWER(REPLACE(LTRIM(RTRIM(ISNULL(EXT, ''))), '.', '')) = 'pdf'",
			"LOWER(ISNULL(NAME, '')) LIKE '%.pdf'",
		)
	} else if nameOK {
		nameExpr = "ISNULL(CAST(NAME AS varchar(200)), '')"
		preds = append(preds, "LOWER(ISNULL(NAME, '')) LIKE '%.pdf'")
	} else if extOK {
		extExpr = "ISNULL(CAST(EXT AS varchar(16)), '')"
		preds = append(preds, "LOWER(REPLACE(LTRIM(RTRIM(ISNULL(EXT, ''))), '.', '')) = 'pdf'")
	} else if fileNameOK {
		nameExpr = "ISNULL(CAST(FileName AS varchar(200)), '')"
		preds = append(preds, "LOWER(ISNULL(FileName, '')) LIKE '%.pdf'")
	}
	if blob != "" {
		preds = append(preds, "SUBSTRING("+blob+", 1, 5) = 0x255044462D")
		extExpr = "CASE WHEN SUBSTRING(" + blob + ", 1, 5) = 0x255044462D THEN 'pdf' ELSE " + extExpr + " END"
	}
	pred := "1 = 0"
	if len(preds) > 0 {
		pred = strings.Join(preds, " OR ")
	}
	where := "PATIENTS_ID = @pid AND (" + pred + ") AND ISNULL(PUBLISHED, 0) = 1"
	if externalOK {
		where += " AND ISNULL(ExternalFile, 0) = 0"
	}
	list := "SELECT TOP 2000 IMAGES_ID, " + nameExpr + ", " + extExpr + ", CAST(0 AS int), CAST(NULL AS datetime), CAST(NULL AS datetime) FROM dbo.IMAGES WHERE " + where + " ORDER BY IMAGES_ID DESC"
	if blob != "" {
		pdf := "SELECT CASE WHEN DATALENGTH(" + blob + ") BETWEEN 1 AND @max THEN " + blob + " ELSE NULL END FROM dbo.IMAGES WHERE IMAGES_ID = @id AND " + where
		return studySQL{list: list, pdf: pdf, mode: studyModeBlob}, true
	}
	meta := "SELECT " + nameExpr + ", CAST(0 AS int), CAST(0 AS int), CAST(ISNULL(PUBLISHED, 0) AS int) FROM dbo.IMAGES WHERE Images_ID = @id AND PATIENTS_ID = @pid"
	return studySQL{list: list, meta: meta, mode: studyModeFile}, true
}

// ParseVirtualDiskRoots parses LK_VIRTUAL_DISK_ROOTS as "id:/abs/path,id2:/abs/path2".
// Paths are never logged by callers; invalid entries are skipped.
func ParseVirtualDiskRoots(raw string) map[int64]string {
	out := map[int64]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		idStr, path, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		path = strings.TrimSpace(path)
		// Accept Unix roots even when unit tests run on Windows; Windows drive roots stay IsAbs.
		if path == "" || (!filepath.IsAbs(path) && !strings.HasPrefix(path, "/")) {
			continue
		}
		clean := filepath.Clean(path)
		if clean == string(filepath.Separator) {
			continue
		}
		out[id] = clean
	}
	return out
}
