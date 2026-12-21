package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
)

type calendarDayDTO struct {
	Date  string   `json:"date"`
	Types []string `json:"types"`
	Count int      `json:"count"`
}

type calendarDateDTO struct {
	Date         string          `json:"date"`
	Appointments []mePlanningDTO `json:"appointments"`
	Visits       []mePlanningDTO `json:"visits"`
	Analyses     []repo.LabPanel `json:"analyses"`
	Studies      []meStudyDTO    `json:"studies"`
}

func (h MeHandler) Calendar(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("patient_id")) != "" {
		response.Error(w, http.StatusForbidden, "FORBIDDEN", "Forbidden")
		return
	}
	if dateRaw := strings.TrimSpace(r.URL.Query().Get("date")); dateRaw != "" {
		day, err := time.Parse("2006-01-02", dateRaw)
		if err != nil {
			response.Error(w, http.StatusBadRequest, "VALIDATION", "date: формат YYYY-MM-DD")
			return
		}
		detail, err := h.Svc.MeCalendarDate(r.Context(), pid, day)
		if err != nil {
			if h.Logger != nil {
				h.Logger.Error("me calendar date failed", "class", "calendar_read", "patient_id", pid)
			}
			response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			return
		}
		now := time.Now()
		out := calendarDateDTO{
			Date:         detail.Date,
			Appointments: planningDTOs(detail.Appointments, now, false, h.WaitlistExamIDs),
			Visits:       planningDTOs(detail.Visits, now, true, h.WaitlistExamIDs),
			Analyses:     detail.Analyses,
			Studies:      studyDTOs(detail.Studies),
		}
		if out.Analyses == nil {
			out.Analyses = []repo.LabPanel{}
		}
		response.OK(w, out)
		return
	}
	monthRaw := strings.TrimSpace(r.URL.Query().Get("month"))
	if monthRaw == "" {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "month: формат YYYY-MM")
		return
	}
	parsed, err := time.Parse("2006-01", monthRaw)
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "month: формат YYYY-MM")
		return
	}
	days, err := h.Svc.MeCalendarMonth(r.Context(), pid, parsed.Year(), int(parsed.Month()))
	if err != nil {
		if h.Logger != nil {
			h.Logger.Error("me calendar month failed", "class", "calendar_read", "patient_id", pid)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := make([]calendarDayDTO, 0, len(days))
	for _, d := range days {
		out = append(out, calendarDayDTO{Date: d.Date, Types: d.Types, Count: d.Count})
	}
	response.OK(w, out)
}

func planningDTOs(rows []repo.PlanningVisit, now time.Time, attended bool, waitlist []int64) []mePlanningDTO {
	out := make([]mePlanningDTO, 0, len(rows))
	for _, row := range rows {
		if repo.IsWaitlistExam(row.ExamName, row.PlExamID, waitlist) {
			continue
		}
		out = append(out, planningDTO(row, now, attended, waitlist))
	}
	return out
}

func studyDTOs(rows []repo.Study) []meStudyDTO {
	out := make([]meStudyDTO, 0, len(rows))
	for _, row := range rows {
		title := studyTitle(row.Kind, row.Title)
		desc := row.Description
		if strings.TrimSpace(desc) == "" {
			desc = title
		}
		avail := row.Availability
		switch avail {
		case repo.StudyAvailable, repo.StudyUnavailable, repo.StudyUnknown:
		default:
			avail = repo.StudyUnknown
		}
		out = append(out, meStudyDTO{
			ID:           row.ID,
			Kind:         studyKind(row.Kind),
			Title:        title,
			StudyDate:    formatStudyDate(row.StudyDate),
			Description:  desc,
			Availability: avail,
		})
	}
	return out
}
