package pilot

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
	// ErrFromEnv means the patient_id comes from server .env and cannot be removed in UI.
	ErrFromEnv = errors.New("pilot from env")
	// ErrNotFound means there is no dashboard row to delete.
	ErrNotFound = errors.New("pilot not found")
	// ErrInvalidPatient means patient_id is not positive.
	ErrInvalidPatient = errors.New("invalid patient_id")
)

// EnvAllowlists are BOT_LINK / REMINDER IDs from process env (pilot-add / compose).
type EnvAllowlists struct {
	BotLink  []int64
	Reminder []int64
	LinkAll  bool
}

// Row is one SQLite pilot_bot_patients record.
type Row struct {
	PatientID             int64
	AllowBotLink          bool
	AllowReminders        bool
	NotificationsDisabled bool
	Comment               string
	AddedBy               string
	UpdatedBy             string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Entry is a merged list item for the dashboard.
type Entry struct {
	PatientID             int64  `json:"patient_id"`
	FromEnv               bool   `json:"from_env"`
	AllowBotLink          bool   `json:"allow_bot_link"`
	AllowReminders        bool   `json:"allow_reminders"`
	NotificationsDisabled bool   `json:"notifications_disabled"`
	Comment               string `json:"comment"`
	Source                string `json:"source"` // "env" | "dashboard"
}

// Revoked is an explicit admin remove for the bot.
type Revoked struct {
	PatientID int64     `json:"patient_id"`
	RevokedAt time.Time `json:"-"`
	RevokedAtRFC3339 string `json:"revoked_at"`
}

// BotPolicy is GET /api/internal/pilot/bot-policy data.
type BotPolicy struct {
	BotLinkAllowlist      []int64   `json:"bot_link_allowlist"`
	ReminderAllowlist     []int64   `json:"reminder_allowlist"`
	NotificationsDisabled []int64   `json:"notifications_disabled"`
	RevokedPatients       []Revoked `json:"revoked_patients"`
}

// Store persists pilot participants in gateway.db.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

func New(db *sql.DB) *Store {
	return &Store{db: db, now: time.Now}
}

func (s *Store) SetClock(now func() time.Time) {
	if s != nil && now != nil {
		s.now = now
	}
}

func (s *Store) ListMerged(ctx context.Context, env EnvAllowlists) ([]Entry, error) {
	rows, err := s.listRows(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Row, len(rows))
	for _, r := range rows {
		byID[r.PatientID] = r
	}
	envSet := map[int64]struct{}{}
	for _, id := range env.BotLink {
		if id > 0 {
			envSet[id] = struct{}{}
		}
	}
	for _, id := range env.Reminder {
		if id > 0 {
			envSet[id] = struct{}{}
		}
	}

	out := make([]Entry, 0, len(envSet)+len(rows))
	seen := map[int64]struct{}{}
	for id := range envSet {
		e := Entry{
			PatientID:      id,
			FromEnv:        true,
			AllowBotLink:   containsID(env.BotLink, id) || env.LinkAll,
			AllowReminders: containsID(env.Reminder, id),
			Source:         "env",
		}
		if r, ok := byID[id]; ok {
			e.NotificationsDisabled = r.NotificationsDisabled
			e.Comment = r.Comment
			// Env IDs keep link/reminder membership from env; sqlite flags still matter for dashboard-only.
			if r.AllowBotLink {
				e.AllowBotLink = true
			}
			if r.AllowReminders {
				e.AllowReminders = true
			}
		}
		out = append(out, e)
		seen[id] = struct{}{}
	}
	for id, r := range byID {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, Entry{
			PatientID:             id,
			FromEnv:               false,
			AllowBotLink:          r.AllowBotLink,
			AllowReminders:        r.AllowReminders,
			NotificationsDisabled: r.NotificationsDisabled,
			Comment:               r.Comment,
			Source:                "dashboard",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PatientID < out[j].PatientID })
	return out, nil
}

func (s *Store) Add(ctx context.Context, patientID int64, actor string, actorID int64, actorSessionVersion int) (Entry, error) {
	if patientID <= 0 {
		return Entry{}, ErrInvalidPatient
	}
	actor = strings.TrimSpace(actor)
	now := s.now().UTC().Format(time.RFC3339)
	err := s.withImmediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if err := staff.CheckActorAdmin(ctx, conn, actorID, actorSessionVersion); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `
INSERT INTO pilot_bot_patients(
  patient_id, allow_bot_link, allow_reminders, notifications_disabled,
  comment, added_by, updated_by, created_at, updated_at
) VALUES (?, 1, 1, 0, '', ?, ?, ?, ?)
ON CONFLICT(patient_id) DO UPDATE SET
  allow_bot_link = 1,
  allow_reminders = 1,
  updated_by = excluded.updated_by,
  updated_at = excluded.updated_at`,
			patientID, actor, actor, now, now)
		if err != nil {
			return fmt.Errorf("pilot add: %w", err)
		}
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	return Entry{
		PatientID:      patientID,
		FromEnv:        false,
		AllowBotLink:   true,
		AllowReminders: true,
		Source:         "dashboard",
	}, nil
}

type Patch struct {
	NotificationsDisabled *bool
	Comment               *string
}

func (s *Store) Patch(ctx context.Context, patientID int64, patch Patch, actor string, env EnvAllowlists, actorID int64, actorSessionVersion int) (Entry, error) {
	if patientID <= 0 {
		return Entry{}, ErrInvalidPatient
	}
	actor = strings.TrimSpace(actor)
	now := s.now().UTC().Format(time.RFC3339)
	fromEnv := containsID(env.BotLink, patientID) || containsID(env.Reminder, patientID) || env.LinkAll
	err := s.withImmediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if err := staff.CheckActorAdmin(ctx, conn, actorID, actorSessionVersion); err != nil {
			return err
		}
		row, err := getRowConn(ctx, conn, patientID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) {
			if !fromEnv && patch.NotificationsDisabled == nil && patch.Comment == nil {
				return ErrNotFound
			}
			disabled := 0
			comment := ""
			if patch.NotificationsDisabled != nil && *patch.NotificationsDisabled {
				disabled = 1
			}
			if patch.Comment != nil {
				comment = strings.TrimSpace(*patch.Comment)
			}
			allowLink, allowRem := 0, 0
			if fromEnv {
				if containsID(env.BotLink, patientID) || env.LinkAll {
					allowLink = 1
				}
				if containsID(env.Reminder, patientID) {
					allowRem = 1
				}
			} else {
				return ErrNotFound
			}
			_, err = conn.ExecContext(ctx, `
INSERT INTO pilot_bot_patients(
  patient_id, allow_bot_link, allow_reminders, notifications_disabled,
  comment, added_by, updated_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				patientID, allowLink, allowRem, disabled, comment, actor, actor, now, now)
			if err != nil {
				return fmt.Errorf("pilot patch insert: %w", err)
			}
			return nil
		}
		disabled := boolToInt(row.NotificationsDisabled)
		comment := row.Comment
		if patch.NotificationsDisabled != nil {
			disabled = boolToInt(*patch.NotificationsDisabled)
		}
		if patch.Comment != nil {
			comment = strings.TrimSpace(*patch.Comment)
		}
		_, err = conn.ExecContext(ctx, `
UPDATE pilot_bot_patients
SET notifications_disabled = ?, comment = ?, updated_by = ?, updated_at = ?
WHERE patient_id = ?`, disabled, comment, actor, now, patientID)
		if err != nil {
			return fmt.Errorf("pilot patch: %w", err)
		}
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	entries, err := s.ListMerged(ctx, env)
	if err != nil {
		return Entry{}, err
	}
	for _, e := range entries {
		if e.PatientID == patientID {
			return e, nil
		}
	}
	return Entry{}, ErrNotFound
}

func (s *Store) Delete(ctx context.Context, patientID int64, env EnvAllowlists, actorID int64, actorSessionVersion int) error {
	if patientID <= 0 {
		return ErrInvalidPatient
	}
	if containsID(env.BotLink, patientID) || containsID(env.Reminder, patientID) {
		return ErrFromEnv
	}
	if env.LinkAll {
		// "*" means everyone is env-sourced for linking; still allow deleting explicit dashboard-only rows
		// that are not numeric env entries. LinkAll alone does not block delete of sqlite-only IDs.
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	return s.withImmediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		if err := staff.CheckActorAdmin(ctx, conn, actorID, actorSessionVersion); err != nil {
			return err
		}
		res, err := conn.ExecContext(ctx, `DELETE FROM pilot_bot_patients WHERE patient_id = ?`, patientID)
		if err != nil {
			return fmt.Errorf("pilot delete: %w", err)
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		if _, err := conn.ExecContext(ctx, `
INSERT INTO pilot_unlink_events(patient_id, created_at) VALUES (?, ?)`, patientID, now); err != nil {
			return fmt.Errorf("pilot unlink event: %w", err)
		}
		return nil
	})
}

func (s *Store) BotPolicy(ctx context.Context, env EnvAllowlists) (BotPolicy, error) {
	rows, err := s.listRows(ctx)
	if err != nil {
		return BotPolicy{}, err
	}
	linkSet := map[int64]struct{}{}
	remSet := map[int64]struct{}{}
	disabled := make([]int64, 0)
	for _, id := range env.BotLink {
		if id > 0 {
			linkSet[id] = struct{}{}
		}
	}
	for _, id := range env.Reminder {
		if id > 0 {
			remSet[id] = struct{}{}
		}
	}
	for _, r := range rows {
		if r.AllowBotLink {
			linkSet[r.PatientID] = struct{}{}
		}
		if r.AllowReminders {
			remSet[r.PatientID] = struct{}{}
		}
		if r.NotificationsDisabled {
			disabled = append(disabled, r.PatientID)
		}
	}
	revoked, err := s.listRevoked(ctx)
	if err != nil {
		return BotPolicy{}, err
	}
	return BotPolicy{
		BotLinkAllowlist:      sortedIDs(linkSet),
		ReminderAllowlist:     sortedIDs(remSet),
		NotificationsDisabled: disabled,
		RevokedPatients:       revoked,
	}, nil
}

func (s *Store) listRows(ctx context.Context) ([]Row, error) {
	rs, err := s.db.QueryContext(ctx, `
SELECT patient_id, allow_bot_link, allow_reminders, notifications_disabled,
       comment, added_by, updated_by, created_at, updated_at
FROM pilot_bot_patients`)
	if err != nil {
		return nil, fmt.Errorf("pilot list: %w", err)
	}
	defer rs.Close()
	var out []Row
	for rs.Next() {
		var r Row
		var link, rem, dis int
		var created, updated string
		if err := rs.Scan(&r.PatientID, &link, &rem, &dis, &r.Comment, &r.AddedBy, &r.UpdatedBy, &created, &updated); err != nil {
			return nil, err
		}
		r.AllowBotLink = link != 0
		r.AllowReminders = rem != 0
		r.NotificationsDisabled = dis != 0
		r.CreatedAt, _ = time.Parse(time.RFC3339, created)
		r.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
		out = append(out, r)
	}
	return out, rs.Err()
}

func (s *Store) getRow(ctx context.Context, patientID int64) (Row, error) {
	var r Row
	var link, rem, dis int
	var created, updated string
	err := s.db.QueryRowContext(ctx, `
SELECT patient_id, allow_bot_link, allow_reminders, notifications_disabled,
       comment, added_by, updated_by, created_at, updated_at
FROM pilot_bot_patients WHERE patient_id = ?`, patientID).Scan(
		&r.PatientID, &link, &rem, &dis, &r.Comment, &r.AddedBy, &r.UpdatedBy, &created, &updated)
	if err != nil {
		return Row{}, err
	}
	r.AllowBotLink = link != 0
	r.AllowReminders = rem != 0
	r.NotificationsDisabled = dis != 0
	r.CreatedAt, _ = time.Parse(time.RFC3339, created)
	r.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	return r, nil
}

func (s *Store) listRevoked(ctx context.Context) ([]Revoked, error) {
	rs, err := s.db.QueryContext(ctx, `
SELECT patient_id, created_at FROM pilot_unlink_events ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("pilot revoked: %w", err)
	}
	defer rs.Close()
	var out []Revoked
	for rs.Next() {
		var patientID int64
		var created string
		if err := rs.Scan(&patientID, &created); err != nil {
			return nil, err
		}
		t := parsePilotTime(created)
		out = append(out, Revoked{
			PatientID:        patientID,
			RevokedAt:        t,
			RevokedAtRFC3339: t.UTC().Format(time.RFC3339Nano),
		})
	}
	return out, rs.Err()
}

// parsePilotTime accepts RFC3339Nano, RFC3339, and legacy SQLite datetime.
func parsePilotTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02 15:04:05.999999999", raw); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return t
	}
	return time.Time{}
}

func containsID(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func sortedIDs(set map[int64]struct{}) []int64 {
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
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

func getRowConn(ctx context.Context, conn *sql.Conn, patientID int64) (Row, error) {
	var r Row
	var link, rem, dis int
	var created, updated string
	err := conn.QueryRowContext(ctx, `
SELECT patient_id, allow_bot_link, allow_reminders, notifications_disabled,
       comment, added_by, updated_by, created_at, updated_at
FROM pilot_bot_patients WHERE patient_id = ?`, patientID).Scan(
		&r.PatientID, &link, &rem, &dis, &r.Comment, &r.AddedBy, &r.UpdatedBy, &created, &updated)
	if err != nil {
		return Row{}, err
	}
	r.AllowBotLink = link != 0
	r.AllowReminders = rem != 0
	r.NotificationsDisabled = dis != 0
	r.CreatedAt, _ = time.Parse(time.RFC3339, created)
	r.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	return r, nil
}
