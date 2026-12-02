package service

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
	_ "modernc.org/sqlite"
)

func TestApplyScheduleCallMark_BranchAndOverlay(t *testing.T) {
	ctx := context.Background()
	sqlite := openMigratedSQLite(t)
	regUser := seedRegistrar(t, sqlite, "kash", "106")
	mssql, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer mssql.Close()
	svc := &Services{MSSQL: mssql, SQLite: sqlite}

	mock.ExpectQuery(`SELECT p.PATIENTS_ID`).WillReturnRows(planningRow(3))
	reg := staff.WithPrincipal(ctx, staff.Principal{
		ID: regUser.ID, Login: regUser.Login, FullName: regUser.FullName,
		Role: staff.RoleRegistrar, BranchIDs: []int{106}, SessionVersion: regUser.SessionVersion,
	})
	_, err = svc.ApplyScheduleCallMark(reg, 15, 0, "reached", "", "kash")
	if !errors.Is(err, staff.ErrBranchForbidden) {
		t.Fatalf("err=%v", err)
	}
	assertNoCallMark(t, sqlite, 15)

	mock.ExpectQuery(`SELECT p.PATIENTS_ID`).WillReturnRows(planningRow(106))
	got, err := svc.ApplyScheduleCallMark(reg, 15, 0, "reached", "", "kash")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mark != "reached" || got.Version != 1 || got.StaffID != regUser.ID {
		t.Fatalf("%+v", got)
	}
	var confirmationsN int
	if err := sqlite.QueryRow(`SELECT COUNT(*) FROM appointment_confirmations`).Scan(&confirmationsN); err != nil {
		t.Fatal(err)
	}
	if confirmationsN != 0 {
		t.Fatalf("confirmations=%d", confirmationsN)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestApplyScheduleCallMark_SessionBumpInsideWrite(t *testing.T) {
	ctx := context.Background()
	sqlite := openMigratedSQLite(t)
	regUser := seedRegistrar(t, sqlite, "kash2", "106")
	mssql, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer mssql.Close()
	svc := &Services{MSSQL: mssql, SQLite: sqlite}

	mock.ExpectQuery(`SELECT p.PATIENTS_ID`).WillReturnRows(planningRow(106))
	if _, err := sqlite.ExecContext(ctx, `UPDATE staff_users SET session_version = session_version + 1 WHERE id = ?`, regUser.ID); err != nil {
		t.Fatal(err)
	}
	reg := staff.WithPrincipal(ctx, staff.Principal{
		ID: regUser.ID, Login: regUser.Login, Role: staff.RoleRegistrar,
		BranchIDs: []int{106}, SessionVersion: regUser.SessionVersion,
	})
	_, err = svc.ApplyScheduleCallMark(reg, 77, 0, "reached", "", "kash2")
	if !errors.Is(err, staff.ErrSessionInvalid) {
		t.Fatalf("err=%v", err)
	}
	assertNoCallMark(t, sqlite, 77)
	var logs int
	if err := sqlite.QueryRow(`SELECT COUNT(*) FROM schedule_call_mark_log WHERE planning_id = 77`).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if logs != 0 {
		t.Fatalf("audit leaked=%d", logs)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func planningRow(branch int64) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"pid", "start", "subj", "exam", "branch"}).
		AddRow(int64(42), "2026-06-26 09:00:00", int64(1), int64(2), branch)
}

func openMigratedSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "dash.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func seedRegistrar(t *testing.T, db *sql.DB, login, branches string) staff.User {
	t.Helper()
	s := staff.New(db)
	u, _, err := s.Create(context.Background(), staff.CreateUser{
		Login: login, FullName: "Регистратор", Role: staff.RoleRegistrar, Branches: branches, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func assertNoCallMark(t *testing.T, db *sql.DB, planningID int64) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schedule_call_marks WHERE planning_id = ?`, planningID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("marks=%d", n)
	}
}
