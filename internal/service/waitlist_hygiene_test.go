package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/confirmations"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

func TestHygiene_CancelledMaxHiddenSoftClosedHistoryKept(t *testing.T) {
	resetSnapStore()
	prevMis, prevEnrich := loadMis, loadPageEnrich
	t.Cleanup(func() {
		loadMis, loadPageEnrich = prevMis, prevEnrich
		resetSnapStore()
	})
	clock := newFakeClock(time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC))
	setMisNow(t, clock.Now)
	loadMis = func(ctx context.Context, db *sql.DB, now time.Time, back, ahead int, examIDs []int64) ([]repo.WaitlistMisRow, error) {
		return nil, nil
	}
	loadPageEnrich = func(ctx context.Context, db *sql.DB, planningIDs, patientIDs, exams []int64, now time.Time, answered map[int64]string) (pageEnrichment, error) {
		return pageEnrichment{live: map[int64]repo.WaitlistPlanningLive{
			81: {
				PlanningID: 81, PatientID: 81, BranchID: 106, Cancelled: 1,
				DateStart: "2026-11-06 15:00:00", PatientName: "Отмена", Phone: "79990000081",
			},
		}}, nil
	}
	db := openWaitlistDB(t, "wl_hyg_cancel")
	insertOpen(t, db, 81, 106, "new")
	svc := &Services{SQLite: db, MSSQL: db}
	ctx := context.Background()
	open, err := svc.DashboardWaitlist(ctx, confirmations.WaitlistListFilter{Source: "max", OpenOnly: true, Page: 1, PerPage: 50})
	if err != nil {
		t.Fatal(err)
	}
	if open.Total != 0 || open.OpenTotal != 0 || len(open.Items) != 0 {
		t.Fatalf("open %+v total=%d open=%d", open.Items, open.Total, open.OpenTotal)
	}
	var status, outcome string
	var n int
	if err := db.QueryRowContext(ctx, `SELECT status, IFNULL(outcome,''), COUNT(*) FROM waitlist WHERE planning_id = 81`).Scan(&status, &outcome, &n); err != nil {
		t.Fatal(err)
	}
	if n != 1 || status != confirmations.WaitlistStatusClosed || outcome != "" {
		t.Fatalf("status=%s outcome=%q rows=%d", status, outcome, n)
	}
	hist, err := svc.DashboardWaitlist(ctx, confirmations.WaitlistListFilter{Source: "max", Page: 1, PerPage: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Items) != 1 || hist.Items[0].PlanningID != 81 || hist.Items[0].Status != confirmations.WaitlistStatusClosed {
		t.Fatalf("history %+v", hist.Items)
	}
}

func TestHygiene_OverdueRegistryHiddenAndCommentKept(t *testing.T) {
	resetSnapStore()
	prevMis, prevEnrich := loadMis, loadPageEnrich
	t.Cleanup(func() {
		loadMis, loadPageEnrich = prevMis, prevEnrich
		resetSnapStore()
	})
	clock := newFakeClock(time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC))
	setMisNow(t, clock.Now)
	const note = "перезвонить после обеда"
	loadMis = func(ctx context.Context, db *sql.DB, now time.Time, back, ahead int, examIDs []int64) ([]repo.WaitlistMisRow, error) {
		return []repo.WaitlistMisRow{
			{PlanningID: 50, PatientID: 1, BranchID: 106, CreatedAt: "2026-11-06 08:00:00", DateStart: "2026-11-06 08:00:00", Comment: "уже прошло"},
			{PlanningID: 51, PatientID: 2, BranchID: 106, CreatedAt: "2026-11-06 11:00:00", DateStart: "2026-11-06 18:00:00", Comment: note, CreatorName: "Регистратор"},
		}, nil
	}
	loadPageEnrich = func(ctx context.Context, db *sql.DB, planningIDs, patientIDs, exams []int64, now time.Time, answered map[int64]string) (pageEnrichment, error) {
		return pageEnrichment{live: map[int64]repo.WaitlistPlanningLive{
			50: {PlanningID: 50, PatientID: 1, BranchID: 106, IsWaitlist: true, DateStart: "2026-11-06 08:00:00"},
			51: {PlanningID: 51, PatientID: 2, BranchID: 106, IsWaitlist: true, DateStart: "2026-11-06 18:00:00"},
		}}, nil
	}
	db := openWaitlistDB(t, "wl_hyg_overdue")
	svc := &Services{SQLite: db, MSSQL: db}
	page, err := svc.DashboardWaitlist(context.Background(), confirmations.WaitlistListFilter{Source: "registry", OpenOnly: true, Page: 1, PerPage: 50})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.OpenTotal != 1 || len(page.Items) != 1 {
		t.Fatalf("total=%d open=%d %+v", page.Total, page.OpenTotal, page.Items)
	}
	got := page.Items[0]
	if got.PlanningID != 51 || got.Comment != note || got.Source != "registry" {
		t.Fatalf("%+v", got)
	}
}
