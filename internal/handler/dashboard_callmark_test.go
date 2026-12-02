package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/confirmations"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

type recordingCallMarkSvc struct {
	fakeDashboardSvc
	planningID int64
	version    int
	mark       string
	noteCode   string
	updatedBy  string
	result     confirmations.ScheduleCallMark
	err        error
}

func (f *recordingCallMarkSvc) DashboardSchedule(ctx context.Context, date time.Time) (repo.DashboardSchedule, error) {
	return f.fakeDashboardSvc.DashboardSchedule(ctx, date)
}

func (f *recordingCallMarkSvc) ApplyScheduleCallMark(ctx context.Context, planningID int64, version int, mark, noteCode, updatedBy string) (confirmations.ScheduleCallMark, error) {
	f.planningID = planningID
	f.version = version
	f.mark = mark
	f.noteCode = noteCode
	f.updatedBy = updatedBy
	if f.err != nil {
		return f.result, f.err
	}
	if f.result.PlanningID == 0 {
		f.result = confirmations.ScheduleCallMark{PlanningID: planningID, Mark: mark, NoteCode: noteCode, Version: version + 1, UpdatedBy: updatedBy, UpdatedAt: "2026-06-26T09:00:00Z"}
	}
	return f.result, nil
}

func TestCallMark_SavesAndLogsIDsOnly(t *testing.T) {
	var logs bytes.Buffer
	svc := &recordingCallMarkSvc{}
	h := DashboardHandler{Svc: svc, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Now: dashboardNow}
	r := httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":0,"mark":" Reached ","note_code":"busy_line"}`))
	r.SetPathValue("planning_id", "15")
	r = withPrincipal(r, staff.Principal{ID: 4, Login: "kash", FullName: "Каширка Рег"})
	w := httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if svc.planningID != 15 || svc.version != 0 || svc.mark != " Reached " || svc.noteCode != "busy_line" {
		t.Fatalf("svc=%+v", svc)
	}
	if !strings.Contains(w.Body.String(), `"mark":"Reached"`) && !strings.Contains(w.Body.String(), `"mark":" Reached "`) {
		t.Fatalf("body=%s", w.Body.String())
	}
	line := logs.String()
	if !strings.Contains(line, "planning_id=15") || !strings.Contains(line, "staff_id=4") {
		t.Fatalf("log=%s", line)
	}
	if strings.Contains(line, "busy_line") || strings.Contains(line, "Reached") || strings.Contains(line, "7900") {
		t.Fatalf("log leaked payload: %s", line)
	}
}

func TestCallMark_ConflictAndValidation(t *testing.T) {
	svc := &recordingCallMarkSvc{
		err:    confirmations.ErrCallMarkChanged,
		result: confirmations.ScheduleCallMark{PlanningID: 15, Mark: "no_answer", Version: 2, UpdatedBy: "reg", UpdatedByName: "Анна"},
	}
	h := DashboardHandler{Svc: svc, Now: dashboardNow}
	r := httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":1,"mark":"callback"}`))
	r.SetPathValue("planning_id", "15")
	w := httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "CALL_MARK_CHANGED") || !strings.Contains(w.Body.String(), `"version":2`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Анна") {
		t.Fatalf("author display missing: %s", w.Body.String())
	}

	r = httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":-1,"mark":"reached"}`))
	r.SetPathValue("planning_id", "15")
	w = httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("negative version: %d %s", w.Code, w.Body.String())
	}

	svc.err = confirmations.ErrUnknownCallMark
	r = httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":1,"mark":"nope"}`))
	r.SetPathValue("planning_id", "15")
	w = httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown: %d %s", w.Code, w.Body.String())
	}

	svc.err = staff.ErrBranchForbidden
	r = httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":1,"mark":"reached"}`))
	r.SetPathValue("planning_id", "15")
	w = httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("forbidden: %d %s", w.Code, w.Body.String())
	}

	svc.err = errors.New("db down")
	var logs bytes.Buffer
	h.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	r = httptest.NewRequest(http.MethodPatch, "/dashboard/schedule/15/call-mark", strings.NewReader(`{"version":1,"mark":"reached","note_code":"secret_note"}`))
	r.SetPathValue("planning_id", "15")
	r = withPrincipal(r, staff.Principal{ID: 9, Login: "reg"})
	w = httptest.NewRecorder()
	h.CallMark(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("internal: %d", w.Code)
	}
	if strings.Contains(logs.String(), "secret_note") || strings.Contains(w.Body.String(), "db down") {
		t.Fatalf("leaked log=%s body=%s", logs.String(), w.Body.String())
	}
}
