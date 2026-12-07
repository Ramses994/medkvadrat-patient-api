package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// ErrStudyNotFound means the attachment is missing, empty, or not owned by the patient.
var ErrStudyNotFound = errors.New("study not found")

const studyPDFMaxBytes = 12 << 20

const studyListSQL = `
SELECT TOP 100
  IMAGES_ID,
  ISNULL(CAST(NAME AS varchar(200)), ''),
  CASE
    WHEN SUBSTRING(IMAGE, 1, 5) = 0x255044462D THEN 'pdf'
    ELSE ISNULL(CAST(EXT AS varchar(16)), '')
  END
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

const studyPDFSQL = `
SELECT CASE
  WHEN DATALENGTH(IMAGE) BETWEEN 1 AND @max THEN IMAGE
  ELSE NULL
END
FROM dbo.IMAGES
WHERE IMAGES_ID = @id
  AND PATIENTS_ID = @pid
  AND ISNULL(PUBLISHED, 0) = 1
  AND ISNULL(ExternalFile, 0) = 0`

type studySQL struct {
	list string
	pdf  string
}

func defaultStudySQL() studySQL {
	return studySQL{list: studyListSQL, pdf: studyPDFSQL}
}

// Study is a patient-owned PDF attachment. Title is a fixed label, never a filename.
type Study struct {
	ID    int64
	Kind  string
	Title string
}

// StudiesByPatient lists PDF attachments owned by patientID (read-only).
func (r *MeRepo) StudiesByPatient(ctx context.Context, patientID int64) ([]Study, error) {
	if patientID <= 0 {
		return nil, ErrStudyNotFound
	}
	plan, err := loadStudySQL(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, plan.list, sql.Named("pid", patientID))
	if err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	defer rows.Close()
	out := make([]Study, 0)
	for rows.Next() {
		var id int64
		var name, ext string
		if err := rows.Scan(&id, &name, &ext); err != nil {
			return nil, fmt.Errorf("visit studies: %w", err)
		}
		if id <= 0 || !looksPDF(name, ext) {
			continue
		}
		kind, title := classifyStudy(name)
		out = append(out, Study{ID: id, Kind: kind, Title: title})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("visit studies: %w", err)
	}
	return out, nil
}

// StudyPDF returns PDF bytes for one attachment owned by patientID.
// A missing, empty, oversized, or non-PDF payload is ErrStudyNotFound.
func (r *MeRepo) StudyPDF(ctx context.Context, patientID, studyID int64) ([]byte, error) {
	if patientID <= 0 || studyID <= 0 {
		return nil, ErrStudyNotFound
	}
	plan, err := loadStudySQL(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("visit study pdf: %w", err)
	}
	var blob []byte
	err = r.db.QueryRowContext(ctx, plan.pdf,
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

func looksPDF(name, ext string) bool {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "pdf" {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".pdf")
}

func classifyStudy(name string) (kind, title string) {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "экг") || strings.Contains(n, "ecg"):
		return "ecg", "ЭКГ"
	case strings.Contains(n, "кдл") || strings.Contains(n, "лаб") || strings.Contains(n, "анализ"):
		return "lab", "Лабораторное исследование"
	default:
		return "study", "Обследование"
	}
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
// Tests replace this so sqlmock sees the classic NAME/EXT/IMAGE statement.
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
		list: "SELECT TOP 0 CAST(NULL AS int), CAST('' AS varchar(200)), CAST('' AS varchar(16)) WHERE 1 = 0",
		pdf:  "SELECT CAST(NULL AS varbinary(8)) WHERE 1 = 0",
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
	plan, ok := buildStudySQL(cols)
	if !ok {
		return unavailableStudySQL(), true
	}
	return plan, true
}

func buildStudySQL(cols map[string]string) (studySQL, bool) {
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
	if nameOK && extOK && blob == "IMAGE" && externalOK {
		return defaultStudySQL(), true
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
	list := "SELECT TOP 100 IMAGES_ID, " + nameExpr + ", " + extExpr + " FROM dbo.IMAGES WHERE " + where + " ORDER BY IMAGES_ID DESC"
	pdf := "SELECT CAST(NULL AS varbinary(8)) FROM dbo.IMAGES WHERE IMAGES_ID = @id AND PATIENTS_ID = @pid AND 1 = 0"
	if blob != "" {
		pdf = "SELECT CASE WHEN DATALENGTH(" + blob + ") BETWEEN 1 AND @max THEN " + blob + " ELSE NULL END FROM dbo.IMAGES WHERE IMAGES_ID = @id AND " + where
	}
	return studySQL{list: list, pdf: pdf}, true
}
