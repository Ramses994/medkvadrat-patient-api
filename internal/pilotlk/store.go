package pilotlk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

var (
	ErrFromEnv      = errors.New("pilot lk from env")
	ErrNotFound     = errors.New("pilot lk not found")
	ErrInvalidPhone = errors.New("invalid phone")
	ErrInvalidID    = errors.New("invalid pilot lk id")
)

// Entry is one whitelist row for the «Пилот ЛК» tab.
type Entry struct {
	ID        int64  `json:"id,omitempty"` // sqlite row id; 0 for env-only (no dashboard row)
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
			e.ID = r.ID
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
			ID:        r.ID,
			Phone:     p,
			PatientID: r.PatientID,
			Comment:   r.Comment,
			Source:    "dashboard",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Phone < out[j].Phone })
	return out, nil
}

// PhoneQuerier is satisfied by *sql.DB, *sql.Tx, and *sql.Conn — used so allow checks can share an open TX.
type PhoneQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) Allows(ctx context.Context, envPhones []string, phone string) (bool, error) {
	return AllowsOn(ctx, s.db, envPhones, phone)
}

// AllowsOn checks env + dashboard allowlist using q (must be the same connection/TX as Consume when MaxOpenConns=1).
// The querier type is an anonymous interface so *sql.Tx satisfies the service type-assert.
func (s *Store) AllowsOn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, envPhones []string, phone string) (bool, error) {
	return AllowsOn(ctx, q, envPhones, phone)
}

func AllowsOn(ctx context.Context, q PhoneQuerier, envPhones []string, phone string) (bool, error) {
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
	err := q.QueryRowContext(ctx, `SELECT 1 FROM pilot_lk_phones WHERE phone = ? LIMIT 1`, phone).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Add upserts a dashboard whitelist phone. Session/role are re-checked inside BEGIN IMMEDIATE.
func (s *Store) Add(ctx context.Context, phone string, patientID int64, comment string, actor staff.Principal) (Entry, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" || len(phone) < 10 {
		return Entry{}, ErrInvalidPhone
	}
	comment = strings.TrimSpace(comment)
	now := s.now().UTC().Format(time.RFC3339)
	actorToken := strconv.FormatInt(actor.ID, 10)
	var out Entry
	err := s.withImmediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if err := staff.CheckActorAdmin(ctx, conn, actor.ID, actor.SessionVersion); err != nil {
			return err
		}
		var id int64
		err := conn.QueryRowContext(ctx, `
INSERT INTO pilot_lk_phones (phone, patient_id, comment, added_by, updated_by, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(phone) DO UPDATE SET
  patient_id = excluded.patient_id,
  comment = excluded.comment,
  updated_by = excluded.updated_by,
  updated_at = excluded.updated_at
RETURNING id`,
			phone, patientID, comment, actorToken, actorToken, now, now).Scan(&id)
		if err != nil {
			return fmt.Errorf("pilot lk add: %w", err)
		}
		if id <= 0 {
			return fmt.Errorf("pilot lk add: missing id")
		}
		out = Entry{
			ID:        id,
			Phone:     phone,
			PatientID: patientID,
			Comment:   comment,
			Source:    "dashboard",
		}
		return nil
	})
	return out, err
}

// Delete removes a dashboard row by opaque sqlite id. Env phones cannot be deleted.
func (s *Store) Delete(ctx context.Context, id int64, envPhones []string, actor staff.Principal) error {
	if id <= 0 {
		return ErrInvalidID
	}
	return s.withImmediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if err := staff.CheckActorAdmin(ctx, conn, actor.ID, actor.SessionVersion); err != nil {
			return err
		}
		var phone string
		err := conn.QueryRowContext(ctx, `SELECT phone FROM pilot_lk_phones WHERE id = ?`, id).Scan(&phone)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("pilot lk lookup: %w", err)
		}
		for _, p := range envPhones {
			if p == phone {
				return ErrFromEnv
			}
		}
		res, err := conn.ExecContext(ctx, `DELETE FROM pilot_lk_phones WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("pilot lk delete: %w", err)
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) withImmediate(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

type row struct {
	ID        int64
	Phone     string
	PatientID int64
	Comment   string
}

func (s *Store) listRows(ctx context.Context) ([]row, error) {
	rs, err := s.db.QueryContext(ctx, `
SELECT id, phone, COALESCE(patient_id, 0), COALESCE(comment, '')
FROM pilot_lk_phones ORDER BY phone`)
	if err != nil {
		return nil, fmt.Errorf("list pilot_lk_phones: %w", err)
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.ID, &r.Phone, &r.PatientID, &r.Comment); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}
