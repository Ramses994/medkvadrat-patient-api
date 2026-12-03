package pilotlk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

var (
	ErrFromEnv      = errors.New("pilot lk from env")
	ErrNotFound     = errors.New("pilot lk not found")
	ErrInvalidPhone = errors.New("invalid phone")
)

// Entry is one whitelist row for the «Пилот ЛК» tab.
type Entry struct {
	Phone     string `json:"phone"`
	PatientID int64  `json:"patient_id,omitempty"`
	FromEnv   bool   `json:"from_env"`
	Comment   string `json:"comment"`
	Source    string `json:"source"` // env | dashboard
}

// Store persists dynamic AUTH_PILOT_WHITELIST overrides in gateway.db.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

func New(db *sql.DB) *Store {
	return &Store{db: db, now: time.Now}
}

func (s *Store) ListMerged(ctx context.Context, envPhones []string) ([]Entry, error) {
	rows, err := s.listRows(ctx)
	if err != nil {
		return nil, err
	}
	byPhone := make(map[string]row, len(rows))
	for _, r := range rows {
		byPhone[r.Phone] = r
	}
	envSet := map[string]struct{}{}
	for _, p := range envPhones {
		p = strings.TrimSpace(p)
		if p != "" {
			envSet[p] = struct{}{}
		}
	}
	out := make([]Entry, 0, len(envSet)+len(rows))
	seen := map[string]struct{}{}
	for p := range envSet {
		e := Entry{Phone: p, FromEnv: true, Source: "env"}
		if r, ok := byPhone[p]; ok {
			e.PatientID = r.PatientID
			e.Comment = r.Comment
		}
		out = append(out, e)
		seen[p] = struct{}{}
	}
	for p, r := range byPhone {
		if _, ok := seen[p]; ok {
			continue
		}
		out = append(out, Entry{
			Phone:     p,
			PatientID: r.PatientID,
			Comment:   r.Comment,
			Source:    "dashboard",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Phone < out[j].Phone })
	return out, nil
}

func (s *Store) Allows(ctx context.Context, envPhones []string, phone string) (bool, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return false, nil
	}
	for _, p := range envPhones {
		if p == phone {
			return true, nil
		}
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM pilot_lk_phones WHERE phone = ? LIMIT 1`, phone).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) Add(ctx context.Context, phone string, patientID int64, comment string, actor staff.Principal) error {
	phone = strings.TrimSpace(phone)
	if phone == "" || len(phone) < 10 {
		return ErrInvalidPhone
	}
	comment = strings.TrimSpace(comment)
	now := s.now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO pilot_lk_phones (phone, patient_id, comment, added_by, updated_by, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(phone) DO UPDATE SET
  patient_id = excluded.patient_id,
  comment = excluded.comment,
  updated_by = excluded.updated_by,
  updated_at = excluded.updated_at`,
		phone, patientID, comment, actor.Login, actor.Login, now, now)
	return err
}

func (s *Store) Delete(ctx context.Context, phone string, envPhones []string) error {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return ErrInvalidPhone
	}
	for _, p := range envPhones {
		if p == phone {
			return ErrFromEnv
		}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM pilot_lk_phones WHERE phone = ?`, phone)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type row struct {
	Phone     string
	PatientID int64
	Comment   string
}

func (s *Store) listRows(ctx context.Context) ([]row, error) {
	rs, err := s.db.QueryContext(ctx, `
SELECT phone, COALESCE(patient_id, 0), COALESCE(comment, '')
FROM pilot_lk_phones ORDER BY phone`)
	if err != nil {
		return nil, fmt.Errorf("list pilot_lk_phones: %w", err)
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.Phone, &r.PatientID, &r.Comment); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}
