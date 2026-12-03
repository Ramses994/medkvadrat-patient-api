package pilotlk

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	_ "modernc.org/sqlite"
	"database/sql"
)

func TestStore_EnvProtectedDeleteAndAllows(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE pilot_lk_phones (
  phone TEXT PRIMARY KEY,
  patient_id INTEGER NOT NULL DEFAULT 0,
  comment TEXT NOT NULL DEFAULT '',
  added_by TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	s.now = func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) }
	actor := staff.Principal{Login: "admin"}
	if err := s.Add(context.Background(), "79991112233", 42, "dash", actor); err != nil {
		t.Fatal(err)
	}
	env := []string{"79990001122"}
	if err := s.Delete(context.Background(), "79990001122", env); err != ErrFromEnv {
		t.Fatalf("env delete: %v", err)
	}
	ok, err := s.Allows(context.Background(), env, "79990001122")
	if err != nil || !ok {
		t.Fatalf("env allow=%v err=%v", ok, err)
	}
	ok, err = s.Allows(context.Background(), env, "79991112233")
	if err != nil || !ok {
		t.Fatalf("dash allow=%v err=%v", ok, err)
	}
	if err := s.Delete(context.Background(), "79991112233", env); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMerged(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].FromEnv || list[0].Phone != "79990001122" {
		t.Fatalf("%+v", list)
	}
}
