package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PilotPatientCard is a read-only PATIENTS card for the dashboard pilot tab.
type PilotPatientCard struct {
	PatientID int64
	FullName  string
	BirthYear int
	BirthDate string // YYYY-MM-DD when known
}

// PilotPhoneByPatientID returns normalized mobile/tel for one card (SELECT only).
func (r *PatientRepo) PilotPhoneByPatientID(ctx context.Context, patientID int64) (string, error) {
	if patientID <= 0 {
		return "", fmt.Errorf("invalid patient_id")
	}
	var mobile, tel, work string
	err := r.db.QueryRowContext(ctx, `
SELECT ISNULL(MOBIL_TELEFON,''), ISNULL(TEL,''), ISNULL(RAB_TEL,'')
FROM PATIENTS WHERE PATIENTS_ID = @id`, sql.Named("id", patientID)).Scan(&mobile, &tel, &work)
	if err != nil {
		return "", err
	}
	for _, raw := range []string{mobile, tel, work} {
		if n := NormalizePhone(raw); n != "" {
			return n, nil
		}
	}
	return "", sql.ErrNoRows
}

// PilotPatientByID loads NOM/PRENOM/PATRONYME/NE_LE for one card (Medialog SELECT only).
func (r *PatientRepo) PilotPatientByID(ctx context.Context, patientID int64) (PilotPatientCard, error) {
	if patientID <= 0 {
		return PilotPatientCard{}, fmt.Errorf("invalid patient_id")
	}
	q := `
SELECT PATIENTS_ID,
  ISNULL(NOM,''), ISNULL(PRENOM,''), ISNULL(PATRONYME,''),
  NE_LE
FROM PATIENTS
WHERE PATIENTS_ID = @id`
	var card PilotPatientCard
	var nom, prenom, patronyme string
	var bd sql.NullTime
	err := r.db.QueryRowContext(ctx, q, sql.Named("id", patientID)).Scan(&card.PatientID, &nom, &prenom, &patronyme, &bd)
	if err == sql.ErrNoRows {
		return PilotPatientCard{}, err
	}
	if err != nil {
		return PilotPatientCard{}, fmt.Errorf("pilot patient by id: %w", err)
	}
	card.FullName = PatientDisplayName(nom, prenom, patronyme)
	if bd.Valid {
		y := bd.Time.Year()
		if y >= 1800 && y <= 2200 {
			card.BirthYear = y
			card.BirthDate = bd.Time.Format("2006-01-02")
		}
	}
	return card, nil
}

// PilotPatientsByPhone finds cards by phone (same matching rules as cabinet search).
func (r *PatientRepo) PilotPatientsByPhone(ctx context.Context, normalized string) ([]PilotPatientCard, error) {
	query := `
SELECT PATIENTS_ID,
  ISNULL(NOM,''), ISNULL(PRENOM,''), ISNULL(PATRONYME,''),
  NE_LE,
  ISNULL(MOBIL_TELEFON,''),
  ISNULL(TEL,''),
  ISNULL(RAB_TEL,'')
FROM PATIENTS
WHERE (` + phoneLikeWhere() + `) AND ` + patientNotArchivedSQL() + `
ORDER BY PATIENTS_ID`
	rows, err := r.db.QueryContext(ctx, query, sql.Named("phone", phoneTail(normalized)))
	if err != nil {
		return nil, fmt.Errorf("pilot patients by phone: %w", err)
	}
	defer rows.Close()
	var out []PilotPatientCard
	for rows.Next() {
		var card PilotPatientCard
		var bd sql.NullTime
		var nom, prenom, patronyme, mobile, tel, work string
		if err := rows.Scan(&card.PatientID, &nom, &prenom, &patronyme, &bd, &mobile, &tel, &work); err != nil {
			return nil, err
		}
		if !HasPhone(mobile, tel, work, normalized) {
			continue
		}
		card.FullName = PatientDisplayName(nom, prenom, patronyme)
		if bd.Valid {
			y := bd.Time.Year()
			if y >= 1800 && y <= 2200 {
				card.BirthYear = y
				card.BirthDate = time.Date(y, bd.Time.Month(), bd.Time.Day(), 0, 0, 0, 0, time.UTC).Format("2006-01-02")
			}
		}
		out = append(out, card)
	}
	return out, rows.Err()
}

// ParsePilotQuery treats digits-only as patient_id when length < 10, otherwise as phone.
func ParsePilotQuery(raw string) (patientID int64, phone string, ok bool) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return 0, "", false
	}
	digits := make([]rune, 0, len(q))
	for _, r := range q {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	d := string(digits)
	if d == "" {
		return 0, "", false
	}
	if len(d) >= 10 {
		n := NormalizePhone(raw)
		if n == "" {
			return 0, "", false
		}
		return 0, n, true
	}
	id, err := strconv.ParseInt(d, 10, 64)
	if err != nil || id <= 0 {
		return 0, "", false
	}
	return id, "", true
}
