package service

import (
	"context"
	"database/sql"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/confirmations"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

func (s *Services) DashboardSchedule(ctx context.Context, date time.Time) (repo.DashboardSchedule, error) {
	rows, err := repo.DashboardPlanningRows(ctx, s.MSSQL, date, s.Config.WaitlistExamIDs)
	if err != nil {
		return repo.DashboardSchedule{}, err
	}

	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.PlanningID)
	}

	raw, err := confirmations.NewRepo(s.SQLite).OverlayByPlanningIDs(ctx, ids)
	if err != nil {
		return repo.DashboardSchedule{}, err
	}
	overlay := make(map[int64]repo.ConfirmationOverlay, len(raw))
	for id, o := range raw {
		overlay[id] = repo.ConfirmationOverlay{Status: o.Status, Version: o.Version}
	}

	sched := repo.BuildDashboardSchedule(date, rows, overlay)
	marks, err := confirmations.NewRepo(s.SQLite).MapByPlanningIDs(ctx, ids)
	if err != nil {
		return repo.DashboardSchedule{}, err
	}
	for i := range sched.Branches {
		for j := range sched.Branches[i].Appointments {
			a := &sched.Branches[i].Appointments[j]
			if m, ok := marks[a.PlanningID]; ok {
				a.CallMark = &repo.DashboardCallMark{
					Mark:      m.Mark,
					NoteCode:  m.NoteCode,
					Version:   m.Version,
					UpdatedBy: m.AuthorDisplay(),
					UpdatedAt: m.UpdatedAt,
				}
			}
		}
	}
	open, err := confirmations.NewRepo(s.SQLite).OpenWaitlistPlanningIDs(ctx, ids)
	if err != nil {
		return repo.DashboardSchedule{}, err
	}
	for i := range sched.Branches {
		for j := range sched.Branches[i].Appointments {
			a := &sched.Branches[i].Appointments[j]
			a.OnWaitlist = open[a.PlanningID]
		}
	}
	return sched, nil
}

// ApplyScheduleCallMark checks the Medialog row (SELECT) and writes only the SQLite overlay.
// Session activity, session_version and branch rights are re-checked inside BEGIN IMMEDIATE.
func (s *Services) ApplyScheduleCallMark(ctx context.Context, planningID int64, version int, mark, noteCode, updatedBy string) (confirmations.ScheduleCallMark, error) {
	if s.MSSQL == nil || s.SQLite == nil || planningID <= 0 {
		return confirmations.ScheduleCallMark{}, confirmations.ErrAppointmentNotFound
	}
	appt, err := repo.PlanningAppointmentByID(ctx, s.MSSQL, planningID)
	if err != nil {
		return confirmations.ScheduleCallMark{}, err
	}
	if !dashboardBranchKnown(appt.BranchID) {
		return confirmations.ScheduleCallMark{}, confirmations.ErrAppointmentNotFound
	}
	p, ok := staff.PrincipalFrom(ctx)
	if ok && !p.Allows(appt.BranchID) {
		return confirmations.ScheduleCallMark{}, staff.ErrBranchForbidden
	}
	branchID := appt.BranchID
	guard := confirmations.SQLGuard(func(conn *sql.Conn) error {
		if !ok {
			return nil
		}
		fresh, err := staff.CheckStaffActor(ctx, conn, p.ID, p.SessionVersion)
		if err != nil {
			return err
		}
		if !fresh.Allows(branchID) {
			return staff.ErrBranchForbidden
		}
		return nil
	})
	return confirmations.NewRepo(s.SQLite).ApplyScheduleCallMark(ctx, planningID, version, mark, noteCode, markAuthor(ctx, updatedBy), time.Now().UTC(), guard)
}

func dashboardBranchKnown(id int) bool {
	for _, branch := range staff.DashboardBranchIDs {
		if branch == id {
			return true
		}
	}
	return false
}
