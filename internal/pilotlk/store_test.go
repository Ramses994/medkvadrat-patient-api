package pilotlk

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func openPilotLKDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-lk.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := store.Migrate(context.Background(), sqlDB); err != nil {
		t.Fatal(err)
	}
	return sqlDB
}

func seedAdmin(t *testing.T, sqlDB *sql.DB) staff.User {
	t.Helper()
	users := staff.New(sqlDB)
	admin, _, err := users.Create(context.Background(), staff.CreateUser{
		Login: "admin", FullName: "Админ", Role: staff.RoleAdmin, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	return admin
}

func TestStore_EnvProtectedDeleteAndAllows(t *testing.T) {
	sqlDB := openPilotLKDB(t)
	admin := seedAdmin(t, sqlDB)
	s := New(sqlDB)
	s.now = func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) }
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, SessionVersion: admin.SessionVersion}
	entry, err := s.Add(context.Background(), "79991112233", 42, "dash", actor)
	if err != nil {
		t.Fatal(err)
	}
	if entry.ID <= 0 {
		t.Fatalf("expected opaque id, got %+v", entry)
	}
	env := []string{"79990001122"}
	// Env phone with no row: delete by fake id after inserting env overlay is not applicable —
	// from_env block happens when the sqlite phone matches env.
	if _, err := sqlDB.Exec(`INSERT INTO pilot_lk_phones(phone, patient_id, comment, added_by, updated_by, created_at, updated_at)
VALUES ('79990001122', 0, '', '0', '0', ?, ?)`, s.now().Format(time.RFC3339), s.now().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	var envID int64
	if err := sqlDB.QueryRow(`SELECT id FROM pilot_lk_phones WHERE phone = '79990001122'`).Scan(&envID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), envID, env, actor); err != ErrFromEnv {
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
	if err := s.Delete(context.Background(), entry.ID, env, actor); err != nil {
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

func TestStore_UpsertReturnsOriginalRowID(t *testing.T) {
	sqlDB := openPilotLKDB(t)
	admin := seedAdmin(t, sqlDB)
	s := New(sqlDB)
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, SessionVersion: admin.SessionVersion}
	a, err := s.Add(context.Background(), "79991110001", 1, "a", actor)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add(context.Background(), "79991110002", 2, "b", actor)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Add(context.Background(), "79991110001", 3, "a2", actor)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != a.ID || again.ID == b.ID {
		t.Fatalf("entry_id=%d want A=%d not B=%d", again.ID, a.ID, b.ID)
	}
	var patientID int64
	if err := sqlDB.QueryRow(`SELECT patient_id FROM pilot_lk_phones WHERE id = ?`, again.ID).Scan(&patientID); err != nil {
		t.Fatal(err)
	}
	if patientID != 3 {
		t.Fatalf("patient_id=%d", patientID)
	}
}

func TestStore_AddRejectsBumpedSession(t *testing.T) {
	sqlDB := openPilotLKDB(t)
	admin := seedAdmin(t, sqlDB)
	s := New(sqlDB)
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, SessionVersion: admin.SessionVersion}
	if _, err := sqlDB.Exec(`UPDATE staff_users SET session_version = session_version + 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.Add(context.Background(), "79991112233", 1, "", actor)
	if err != staff.ErrSessionInvalid {
		t.Fatalf("err=%v", err)
	}
	var n int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM pilot_lk_phones`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestStore_DeleteRejectsDemotedAdmin(t *testing.T) {
	sqlDB := openPilotLKDB(t)
	admin := seedAdmin(t, sqlDB)
	s := New(sqlDB)
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, SessionVersion: admin.SessionVersion}
	entry, err := s.Add(context.Background(), "79991112233", 1, "", actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`UPDATE staff_users SET role = ? WHERE id = ?`, staff.RoleRegistrar, admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), entry.ID, nil, actor); err != staff.ErrNotAdmin {
		t.Fatalf("err=%v", err)
	}
	var n int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM pilot_lk_phones WHERE id = ?`, entry.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("row removed: n=%d err=%v", n, err)
	}
}
