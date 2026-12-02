package confirmations

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
	_ "modernc.org/sqlite"
)

func TestScheduleCallMark_AuditAndVersion(t *testing.T) {
	ctx := context.Background()
	db := migrateCallMarkDB(t)
	repo := NewRepo(db)
	author := Author{Login: "reg1", ID: 4, Name: "Иванова Анна"}
	now := time.Date(2026, 6, 26, 9, 0, 0, 0, time.UTC)

	first, err := repo.ApplyScheduleCallMark(ctx, 15, 0, "reached", "busy_line", author, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || first.Mark != "reached" || first.NoteCode != "busy_line" || first.StaffID != 4 || first.UpdatedBy != "reg1" || first.UpdatedByName != "Иванова Анна" {
		t.Fatalf("%+v", first)
	}
	assertCallMarkLog(t, db, 1, 15, 4, "reg1", "Иванова Анна", "reached")
	assertConfirmationsUntouched(t, db)

	stale, err := repo.ApplyScheduleCallMark(ctx, 15, 0, "no_answer", "", author, now.Add(time.Minute), nil)
	if !errors.Is(err, ErrCallMarkChanged) || stale.Version != 1 {
		t.Fatalf("stale err=%v row=%+v", err, stale)
	}
	assertCallMarkLog(t, db, 1, 15, 4, "reg1", "Иванова Анна", "reached")

	second, err := repo.ApplyScheduleCallMark(ctx, 15, 1, "callback", "", Author{Login: "reg2", ID: 8, Name: "Петров"}, now.Add(2*time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Version != 2 || second.Mark != "callback" || second.StaffID != 8 {
		t.Fatalf("%+v", second)
	}
	assertCallMarkLog(t, db, 2, 15, 8, "reg2", "Петров", "callback")
	assertConfirmationsUntouched(t, db)

	mapped, err := repo.MapByPlanningIDs(ctx, []int64{15, 99})
	if err != nil {
		t.Fatal(err)
	}
	if mapped[15].Mark != "callback" || mapped[15].Version != 2 {
		t.Fatalf("%+v", mapped)
	}
	if _, ok := mapped[99]; ok {
		t.Fatal("unexpected mark")
	}

	if _, err := repo.ApplyScheduleCallMark(ctx, 15, 2, "nope", "", author, now, nil); !errors.Is(err, ErrUnknownCallMark) {
		t.Fatalf("unknown mark err=%v", err)
	}
	assertCallMarkLog(t, db, 2, 15, 8, "reg2", "Петров", "callback")
}

func migrateCallMarkDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "call.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func assertCallMarkLog(t *testing.T, db *sql.DB, wantN int, planningID, staffID int64, login, name, mark string) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schedule_call_mark_log`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != wantN {
		t.Fatalf("log rows=%d want %d", n, wantN)
	}
	var gotPlanning, gotStaff int64
	var gotLogin, gotName, gotMark string
	err := db.QueryRow(`SELECT planning_id, IFNULL(staff_id,0), IFNULL(staff_login,''), IFNULL(staff_name,''), mark
FROM schedule_call_mark_log ORDER BY id DESC LIMIT 1`).Scan(&gotPlanning, &gotStaff, &gotLogin, &gotName, &gotMark)
	if err != nil {
		t.Fatal(err)
	}
	if gotPlanning != planningID || gotStaff != staffID || gotLogin != login || gotName != name || gotMark != mark {
		t.Fatalf("log planning=%d staff=%d login=%q name=%q mark=%q", gotPlanning, gotStaff, gotLogin, gotName, gotMark)
	}
}

func assertConfirmationsUntouched(t *testing.T, db *sql.DB) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM appointment_confirmations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("appointment_confirmations=%d", n)
	}
}
