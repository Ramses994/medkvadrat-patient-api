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
	mssql, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}
	defer mssql.Close()
	svc := &Services{MSSQL: mssql, SQLite: sqlite}

	mock.ExpectQuery(`SELECT p.PATIENTS_ID`).WillReturnRows(planningRow(3))
	reg := staff.WithPrincipal(ctx, staff.Principal{ID: 4, Login: "kash", FullName: "Рег Каширка", BranchIDs: []int{106}})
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
	if got.Mark != "reached" || got.Version != 1 || got.StaffID != 4 {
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
