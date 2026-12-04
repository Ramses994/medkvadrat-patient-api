package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrStudyNotFound means the attachment is missing, empty, or not owned by the patient.
var ErrStudyNotFound = errors.New("study not found")

const studyPDFMaxBytes = 12 << 20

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
	rows, err := r.db.QueryContext(ctx, `
SELECT TOP 100
  IMAGES_ID,
  ISNULL(CAST(NAME AS varchar(200)), ''),
  ISNULL(CAST(EXT AS varchar(16)), '')
FROM IMAGES
WHERE PATIENTS_ID = @pid
  AND (
    LOWER(REPLACE(LTRIM(RTRIM(ISNULL(EXT, ''))), '.', '')) = 'pdf'
    OR LOWER(ISNULL(NAME, '')) LIKE '%.pdf'
  )
ORDER BY IMAGES_ID DESC`,
		sql.Named("pid", patientID),
	)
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
	var blob []byte
	err := r.db.QueryRowContext(ctx, `
SELECT CASE
  WHEN DATALENGTH(IMAGE) BETWEEN 1 AND @max THEN IMAGE
  ELSE NULL
END
FROM IMAGES
WHERE IMAGES_ID = @id
  AND PATIENTS_ID = @pid`,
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
