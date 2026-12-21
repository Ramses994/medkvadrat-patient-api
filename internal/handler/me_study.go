package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
)

type meStudyDTO struct {
	ID           int64   `json:"study_id"`
	Kind         string  `json:"kind"`
	Title        string  `json:"title"`
	StudyDate    *string `json:"study_date"` // YYYY-MM-DD or YYYY-MM-DDTHH:MM:SS; null when unknown
	Description  string  `json:"description"`
	Availability string  `json:"availability"`
}

func (h MeHandler) Studies(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	rows, err := h.Svc.MeStudies(r.Context(), pid)
	if err != nil {
		if h.Logger != nil {
			h.Logger.Error("me studies failed", "patient_id", pid, "class", "study_read")
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	yearFilter := 0
	if y := strings.TrimSpace(r.URL.Query().Get("year")); y != "" {
		n, nerr := strconv.Atoi(y)
		if nerr != nil || n < 1900 || n > 2100 {
			response.Error(w, http.StatusBadRequest, "VALIDATION", "year: формат YYYY")
			return
		}
		yearFilter = n
	}
	out := make([]meStudyDTO, 0, len(rows))
	seen := map[int]struct{}{}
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
		dto := meStudyDTO{
			ID:           row.ID,
			Kind:         studyKind(row.Kind),
			Title:        title,
			StudyDate:    formatStudyDate(row.StudyDate),
			Description:  desc,
			Availability: avail,
		}
		if dto.StudyDate != nil {
			if y := yearFromStamp(*dto.StudyDate); y > 0 {
				seen[y] = struct{}{}
				if yearFilter != 0 && y != yearFilter {
					continue
				}
			} else if yearFilter != 0 {
				continue
			}
		} else if yearFilter != 0 {
			continue
		}
		out = append(out, dto)
	}
	response.OK(w, meHistoryListDTO{Items: out, AvailableYears: sortedYears(seen)})
}

func formatStudyDate(t *time.Time) *string {
	if t == nil {
		return nil
	}
	u := t.UTC()
	// Same rule as Web publicStudyDateLabel / repo.studyDateHasClock:
	// midnight → date only; first minute of day (00:01) and later → date+time.
	if !repo.StudyDateHasClock(u) {
		s := u.Format("2006-01-02")
		return &s
	}
	s := u.Format("2006-01-02T15:04:05")
	return &s
}

func (h MeHandler) StudyFile(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	studyID, err := strconv.ParseInt(r.PathValue("study_id"), 10, 64)
	if err != nil || studyID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "study_id")
		return
	}
	blob, err := h.Svc.MeStudyPDF(r.Context(), pid, studyID)
	if err != nil {
		if errors.Is(err, repo.ErrStudyNotFound) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Файл обследования недоступен.")
			return
		}
		if errors.Is(err, repo.ErrStudyUnavailable) {
			if h.Logger != nil {
				h.Logger.Error("me study file failed", "patient_id", pid, "study_id", studyID, "class", "study_read")
			}
			response.Error(w, http.StatusServiceUnavailable, "STUDY_UNAVAILABLE", "Файл обследования временно недоступен.")
			return
		}
		if h.Logger != nil {
			h.Logger.Error("me study file failed", "patient_id", pid, "study_id", studyID, "class", "study_read")
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(blob)
}

func studyKind(kind string) string {
	switch kind {
	case "ecg", "lab", "study", "uzi", "xray", "ct", "mri", "holter", "echo", "endo", "spiro", "mmg":
		return kind
	default:
		return "study"
	}
}

func studyTitle(kind, title string) string {
	switch studyKind(kind) {
	case "ecg":
		return "ЭКГ"
	case "lab":
		return "КДЛ (Результат исследования)"
	case "uzi":
		return "УЗИ"
	case "xray":
		return "Рентген"
	case "ct":
		return "КТ"
	case "mri":
		return "МРТ"
	case "holter":
		return "Холтер"
	case "echo":
		return "ЭхоКГ"
	case "endo":
		return "Эндоскопия"
	case "spiro":
		return "Спирометрия"
	case "mmg":
		return "Маммография"
	default:
		_ = title
		return "Обследование"
	}
}
