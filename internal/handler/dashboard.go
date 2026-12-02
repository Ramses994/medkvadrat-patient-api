package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/confirmations"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

const dashboardDateLayout = "2006-01-02"

type DashboardService interface {
	DashboardSchedule(ctx context.Context, date time.Time) (repo.DashboardSchedule, error)
	ApplyScheduleCallMark(ctx context.Context, planningID int64, version int, mark, noteCode, updatedBy string) (confirmations.ScheduleCallMark, error)
}

type DashboardHandler struct {
	Svc    DashboardService
	Logger *slog.Logger
	Now    func() time.Time
}

type dashboardOtherAppointmentDTO struct {
	PlanningID int64  `json:"planning_id"`
	Time       string `json:"time"`
	DoctorName string `json:"doctor_name"`
	DoctorID   int64  `json:"doctor_id"`
	BranchID   int    `json:"branch_id"`
}

type dashboardCallMarkDTO struct {
	Mark      string `json:"mark"`
	NoteCode  string `json:"note_code"`
	Version   int    `json:"version"`
	UpdatedBy string `json:"updated_by"`
	UpdatedAt string `json:"updated_at"`
}

type dashboardAppointmentDTO struct {
	PlanningID        int64                          `json:"planning_id"`
	Time              string                         `json:"time"`
	PatientName       string                         `json:"patient_name"`
	PatientID         int64                          `json:"patient_id"`
	PatientPhone      string                         `json:"patient_phone"`
	DoctorName        string                         `json:"doctor_name"`
	DoctorID          int64                          `json:"doctor_id"`
	Status            int                            `json:"status"`
	Confirmation      *string                        `json:"confirmation"`
	ConfirmationHint  string                         `json:"confirmation_hint,omitempty"`
	IsWaitlist        bool                           `json:"is_waitlist"`
	OnWaitlist        bool                           `json:"on_waitlist,omitempty"`
	OtherAppointments []dashboardOtherAppointmentDTO `json:"other_appointments"`
	CallMark          *dashboardCallMarkDTO          `json:"call_mark"`
}

type callMarkPatchRequest struct {
	Version  int    `json:"version"`
	Mark     string `json:"mark"`
	NoteCode string `json:"note_code"`
}

type dashboardBranchDTO struct {
	BranchID     int                       `json:"branch_id"`
	BranchCode   string                    `json:"branch_code"`
	Name         string                    `json:"name"`
	Appointments []dashboardAppointmentDTO `json:"appointments"`
}

type dashboardScheduleDTO struct {
	Date     string               `json:"date"`
	Branches []dashboardBranchDTO `json:"branches"`
}

func (h DashboardHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now().In(moscowLocation())
}

func parseDashboardDate(raw string, now time.Time) (time.Time, error) {
	loc := moscowLocation()
	if raw == "" {
		n := now.In(loc)
		return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc), nil
	}
	t, err := time.ParseInLocation(dashboardDateLayout, raw, loc)
	if err != nil {
		return time.Time{}, err
	}
	return t, nil
}

func (h DashboardHandler) Schedule(w http.ResponseWriter, r *http.Request) {
	date, err := parseDashboardDate(r.URL.Query().Get("date"), h.now())
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "date: формат YYYY-MM-DD")
		return
	}
	if _, code, msg := dashboardBranches(r); code != 0 {
		kind := "VALIDATION"
		if code == http.StatusForbidden {
			kind = "FORBIDDEN"
		}
		response.Error(w, code, kind, msg)
		return
	}

	sched, err := h.Svc.DashboardSchedule(r.Context(), date)
	if err != nil {
		h.Logger.Error("dashboard schedule failed", "err", err)
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}

	branches := make([]dashboardBranchDTO, 0, len(sched.Branches))
	for _, b := range sched.Branches {
		if !scheduleBranchVisible(r, b.BranchID) {
			continue
		}
		appts := make([]dashboardAppointmentDTO, 0, len(b.Appointments))
		for _, a := range b.Appointments {
			appts = append(appts, appointmentDTO(r, a))
		}
		branches = append(branches, dashboardBranchDTO{
			BranchID:     b.BranchID,
			BranchCode:   b.BranchCode,
			Name:         b.Name,
			Appointments: appts,
		})
	}

	w.Header().Set("Cache-Control", "no-store")
	response.OK(w, dashboardScheduleDTO{
		Date:     sched.Date,
		Branches: branches,
	})
}

func appointmentDTO(r *http.Request, a repo.DashboardAppointment) dashboardAppointmentDTO {
	others := make([]dashboardOtherAppointmentDTO, 0, len(a.OtherAppointments))
	for _, o := range a.OtherAppointments {
		if !scheduleBranchVisible(r, o.BranchID) {
			continue
		}
		others = append(others, dashboardOtherAppointmentDTO{
			PlanningID: o.PlanningID,
			Time:       o.Time,
			DoctorName: displayDoctorName(o.DoctorName),
			DoctorID:   o.DoctorID,
			BranchID:   o.BranchID,
		})
	}
	dto := dashboardAppointmentDTO{
		PlanningID:        a.PlanningID,
		Time:              a.Time,
		PatientName:       a.PatientName,
		PatientID:         a.PatientID,
		PatientPhone:      a.PatientPhone,
		DoctorName:        displayDoctorName(a.DoctorName),
		DoctorID:          a.DoctorID,
		Status:            a.Status,
		Confirmation:      a.Confirmation,
		ConfirmationHint:  a.ConfirmationHint,
		IsWaitlist:        a.IsWaitlist,
		OnWaitlist:        a.OnWaitlist,
		OtherAppointments: others,
	}
	if a.CallMark != nil {
		dto.CallMark = &dashboardCallMarkDTO{
			Mark:      a.CallMark.Mark,
			NoteCode:  a.CallMark.NoteCode,
			Version:   a.CallMark.Version,
			UpdatedBy: a.CallMark.UpdatedBy,
			UpdatedAt: a.CallMark.UpdatedAt,
		}
	}
	return dto
}

func callMarkBody(mark confirmations.ScheduleCallMark) dashboardCallMarkDTO {
	return dashboardCallMarkDTO{
		Mark:      mark.Mark,
		NoteCode:  mark.NoteCode,
		Version:   mark.Version,
		UpdatedBy: mark.AuthorDisplay(),
		UpdatedAt: mark.UpdatedAt,
	}
}

func (h DashboardHandler) CallMark(w http.ResponseWriter, r *http.Request) {
	planningID, err := strconv.ParseInt(r.PathValue("planning_id"), 10, 64)
	if err != nil || planningID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "planning_id: положительное целое")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректное тело запроса")
		return
	}
	var req callMarkPatchRequest
	if err := json.Unmarshal(body, &req); err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректный JSON")
		return
	}
	if req.Version < 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "version: неотрицательное число")
		return
	}
	staffID := int64(0)
	if p, ok := staff.PrincipalFrom(r.Context()); ok {
		staffID = p.ID
	}
	mark, err := h.Svc.ApplyScheduleCallMark(r.Context(), planningID, req.Version, req.Mark, req.NoteCode, middleware.StaffUpdatedBy(r))
	if err != nil {
		h.writeCallMarkErr(w, err, planningID, staffID, mark)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("schedule call mark saved", "planning_id", planningID, "staff_id", staffID)
	}
	w.Header().Set("Cache-Control", "no-store")
	response.OK(w, callMarkBody(mark))
}

func (h DashboardHandler) writeCallMarkErr(w http.ResponseWriter, err error, planningID, staffID int64, mark confirmations.ScheduleCallMark) {
	switch {
	case errors.Is(err, confirmations.ErrAppointmentNotFound):
		response.Error(w, http.StatusNotFound, "NOT_FOUND", "Запись не найдена")
	case errors.Is(err, confirmations.ErrCallMarkChanged):
		response.ErrorWithData(w, http.StatusConflict, "CALL_MARK_CHANGED", "Отметку уже изменил другой сотрудник", callMarkBody(mark))
	case errors.Is(err, confirmations.ErrUnknownCallMark):
		response.Error(w, http.StatusUnprocessableEntity, "VALIDATION", "Недопустимая отметка звонка")
	case errors.Is(err, staff.ErrBranchForbidden):
		response.Error(w, http.StatusForbidden, "FORBIDDEN", "Нет доступа к этому филиалу")
	case errors.Is(err, staff.ErrSessionInvalid):
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Сессия недействительна")
	default:
		if h.Logger != nil {
			h.Logger.Error("schedule call mark failed", "err_class", callMarkErrClass(err), "planning_id", planningID, "staff_id", staffID)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
}

func callMarkErrClass(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "internal"
	}
}

func scheduleBranchVisible(r *http.Request, branch int) bool {
	p, ok := staff.PrincipalFrom(r.Context())
	ids, code, _ := dashboardBranches(r)
	if code != 0 {
		return false
	}
	if len(ids) > 0 && !branchInList(ids, branch) {
		return false
	}
	if !ok {
		return true
	}
	return p.Allows(branch)
}

func dashboardBranches(r *http.Request) ([]int, int, string) {
	p, has := staff.PrincipalFrom(r.Context())
	raw := strings.TrimSpace(r.URL.Query().Get("branch"))
	if raw == "" {
		return nil, 0, ""
	}
	var ids []int
	seen := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		b, err := strconv.Atoi(part)
		if err != nil || !knownDashboardBranch(b) {
			return nil, http.StatusBadRequest, "branch: 106, 3 или 496"
		}
		if has && !p.Allows(b) {
			return nil, http.StatusForbidden, "Нет доступа к этому филиалу"
		}
		if !seen[b] {
			seen[b] = true
			ids = append(ids, b)
		}
	}
	if len(ids) == 0 {
		return nil, http.StatusBadRequest, "branch: 106, 3 или 496"
	}
	return ids, 0, ""
}

func knownDashboardBranch(id int) bool {
	for _, b := range staff.DashboardBranchIDs {
		if b == id {
			return true
		}
	}
	return false
}

func branchInList(ids []int, branch int) bool {
	for _, id := range ids {
		if id == branch {
			return true
		}
	}
	return false
}
