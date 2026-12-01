package pilot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	sqlDB, err := db.OpenSQLite(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := store.Migrate(context.Background(), sqlDB); err != nil {
		t.Fatal(err)
	}
	s := New(sqlDB)
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return fixed })
	return s
}

func TestMergeEnvAndSQLite(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	env := EnvAllowlists{BotLink: []int64{10, 20}, Reminder: []int64{20, 30}}
	if _, err := s.Add(ctx, 40, "admin", 0, 0); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMerged(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	by := map[int64]Entry{}
	for _, e := range list {
		by[e.PatientID] = e
	}
	if !by[10].FromEnv || !by[20].FromEnv || !by[30].FromEnv {
		t.Fatalf("env flags: %+v", by)
	}
	if by[40].FromEnv || by[40].Source != "dashboard" {
		t.Fatalf("dashboard entry: %+v", by[40])
	}
	if !by[10].AllowBotLink || by[10].AllowReminders {
		t.Fatalf("id 10 flags: %+v", by[10])
	}
	if !by[20].AllowBotLink || !by[20].AllowReminders {
		t.Fatalf("id 20 flags: %+v", by[20])
	}
}

func TestDeleteFromEnvRejected(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	env := EnvAllowlists{BotLink: []int64{10}, Reminder: []int64{10}}
	if err := s.Delete(ctx, 10, env, 0, 0); err != ErrFromEnv {
		t.Fatalf("got %v", err)
	}
}

func TestNotificationsDisabledToggle(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	env := EnvAllowlists{BotLink: []int64{10}, Reminder: []int64{10}}
	dis := true
	e, err := s.Patch(ctx, 10, Patch{NotificationsDisabled: &dis}, "admin", env, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !e.FromEnv || !e.NotificationsDisabled {
		t.Fatalf("%+v", e)
	}
	pol, err := s.BotPolicy(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(pol.NotificationsDisabled) != 1 || pol.NotificationsDisabled[0] != 10 {
		t.Fatalf("%+v", pol.NotificationsDisabled)
	}
}

func TestRevokedPatientsOnDelete(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	env := EnvAllowlists{}
	if _, err := s.Add(ctx, 77, "admin", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, 77, env, 0, 0); err != nil {
		t.Fatal(err)
	}
	pol, err := s.BotPolicy(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(pol.RevokedPatients) != 1 || pol.RevokedPatients[0].PatientID != 77 {
		t.Fatalf("%+v", pol.RevokedPatients)
	}
	if pol.RevokedPatients[0].RevokedAtRFC3339 == "" {
		t.Fatal("revoked_at empty")
	}
	for _, id := range pol.BotLinkAllowlist {
		if id == 77 {
			t.Fatal("deleted id still in allowlist")
		}
	}
}

func TestRevokedAtUsesRFC3339Nano(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 123456789, time.UTC)
	s.SetClock(func() time.Time { return fixed })
	if _, err := s.Add(ctx, 88, "admin", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, 88, EnvAllowlists{}, 0, 0); err != nil {
		t.Fatal(err)
	}
	pol, err := s.BotPolicy(ctx, EnvAllowlists{})
	if err != nil {
		t.Fatal(err)
	}
	got := pol.RevokedPatients[0].RevokedAtRFC3339
	want := fixed.Format(time.RFC3339Nano)
	if got != want {
		t.Fatalf("revoked_at=%q want=%q", got, want)
	}
	parsed, err := time.Parse(time.RFC3339Nano, got)
	if err != nil || !parsed.Equal(fixed) {
		t.Fatalf("parse nano: %v got=%v", err, parsed)
	}
	// Legacy second-precision rows still parse.
	legacy := parsePilotTime("2026-12-01T12:00:00Z")
	if legacy.IsZero() {
		t.Fatal("legacy RFC3339 must parse")
	}
}
