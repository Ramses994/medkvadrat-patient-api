package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/medialogwrite"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
)

type MeService interface {
	MeProfile(ctx context.Context, patientID int64) (repo.Profile, error)
	MeAppointments(ctx context.Context, patientID int64, now time.Time, kind string) ([]repo.PlanningVisit, error)
	MeVisits(ctx context.Context, patientID int64, from, to time.Time) ([]repo.PlanningVisit, error)
	MeVisitResult(ctx context.Context, patientID, planningID int64) (repo.VisitResult, error)
	MeChartResult(ctx context.Context, patientID, motconsuID int64) (repo.VisitResult, error)
	MeCards(ctx context.Context, patientID int64) ([]Candidate, error)
	MeStudies(ctx context.Context, patientID int64) ([]repo.Study, error)
	MeStudyPDF(ctx context.Context, patientID, studyID int64) ([]byte, error)
	MeHistoryYears(ctx context.Context, patientID int64) ([]int, error)
	MeCalendarMonth(ctx context.Context, patientID int64, year, month int) ([]repo.CalendarDay, error)
	MeCalendarDate(ctx context.Context, patientID int64, day time.Time) (repo.CalendarDateDetail, error)
	LabPanels(ctx context.Context, patientID string, daysBack int) ([]repo.LabPanel, error)
}

type MeHandler struct {
	Svc             MeService
	Logger          *slog.Logger
	WriteGuard      medialogwrite.HTTPDeps
	CancelMinHours  int
	WaitlistExamIDs []int64
}

type meProfileDTO struct {
	PatientID   int64   `json:"patient_id"`
	FullName    string  `json:"full_name"`
	SelectLabel string  `json:"select_label,omitempty"` // «Имя Отчество Ф.» for chrome chip
	Phone       string  `json:"phone"`
	BirthDate   *string `json:"birth_date,omitempty"` // YYYY-MM-DD from NE_LE
	BirthYear   *int    `json:"birth_year,omitempty"` // from GOD_ROGDENIQ when NE_LE empty
	Email       string  `json:"email"`
}

func (h MeHandler) Profile(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	p, err := h.Svc.MeProfile(r.Context(), pid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Пациент не найден")
			return
		}
		h.Logger.Error("me profile failed", "class", "profile_read", "patient_id", pid)
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := meProfileDTO{
		PatientID:   p.PatientID,
		FullName:    p.FullName,
		SelectLabel: p.SelectLabel,
		Phone:       repo.MaskPhoneDisplay(p.Phone),
		Email:       repo.MaskEmailDisplay(p.Email),
	}
	if p.BirthDate != nil {
		s := p.BirthDate.UTC().Format("2006-01-02")
		out.BirthDate = &s
	} else {
		out.BirthYear = p.BirthYear
	}
	response.OK(w, out)
}

type meBranchDTO struct {
	ID      int     `json:"id"`
	Name    string  `json:"name"`
	Address *string `json:"address"`
}

type meDoctorDTO struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type mePlanningDTO struct {
	PlanningID   int64        `json:"planning_id"`
	MotconsuID   int64        `json:"motconsu_id,omitempty"`
	StartsAt     string       `json:"starts_at"`
	DurationMin  int          `json:"duration_min"`
	State        string       `json:"state"`
	IsWaitlist   bool         `json:"is_waitlist"`
	Branch       *meBranchDTO `json:"branch"`
	Doctor       *meDoctorDTO `json:"doctor"`
	ExamName     *string      `json:"exam_name"`
	Confirmation *string      `json:"confirmation"`
}

func planningDTO(v repo.PlanningVisit, now time.Time, forceAttended bool, waitlistIDs []int64) mePlanningDTO {
	waitlist := repo.IsWaitlistExam(v.ExamName, v.PlExamID, waitlistIDs)
	state := repo.PlanningVisitState(v.Cancelled, v.Arrived, v.StartsAtFull, now, waitlist)
	if forceAttended {
		state = "attended"
	}
	dto := mePlanningDTO{
		PlanningID:   v.PlanningID,
		MotconsuID:   v.MotconsuID,
		StartsAt:     v.StartsAt,
		DurationMin:  v.DurationMin,
		State:        state,
		IsWaitlist:   waitlist,
		Confirmation: v.Confirmation,
	}
	if name, addr, ok := repo.PlanningBranch(v.BranchID, v.BranchCode); ok {
		dto.Branch = &meBranchDTO{ID: v.BranchID, Name: name, Address: addr}
	}
	if v.MedecinsID.Valid && v.MedecinsID.Int64 > 0 {
		dto.Doctor = &meDoctorDTO{ID: v.MedecinsID.Int64, Name: v.DoctorName}
	}
	if v.ExamName != "" || v.ExamWebName != "" {
		exam := repo.DisplayService(v.ExamWebName, v.ExamName)
		if exam != "" {
			dto.ExamName = &exam
		}
	}
	return dto
}

func (h MeHandler) Appointments(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	kind := r.URL.Query().Get("status")
	now := time.Now()
	rows, err := h.Svc.MeAppointments(r.Context(), pid, now, kind)
	if err != nil {
		if err.Error() == "invalid kind" {
			response.Error(w, http.StatusBadRequest, "VALIDATION", "status: upcoming|past")
			return
		}
		h.Logger.Error("me appointments failed", "err", err, "patient_id", pid)
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := make([]mePlanningDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, planningDTO(row, now, false, h.WaitlistExamIDs))
	}
	response.OK(w, out)
}

func (h MeHandler) Visits(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	now := time.Now()
	from, to, err := parseVisitWindow(r.URL.Query().Get("from"), r.URL.Query().Get("to"), r.URL.Query().Get("year"), now)
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", err.Error())
		return
	}
	rows, err := h.Svc.MeVisits(r.Context(), pid, from, to)
	if err != nil {
		h.Logger.Error("me visits failed", "class", "visit_read", "patient_id", pid)
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := make([]mePlanningDTO, 0, len(rows))
	for _, row := range rows {
		// SQL already drops name-based waitlist; drop configured waitlist exam ids too.
		if row.PlanningID > 0 && repo.IsWaitlistExam(row.ExamName, row.PlExamID, h.WaitlistExamIDs) {
			continue
		}
		out = append(out, planningDTO(row, now, true, h.WaitlistExamIDs))
	}
	years, yerr := h.Svc.MeHistoryYears(r.Context(), pid)
	if yerr != nil {
		years = yearsFromVisitDTOs(out)
	}
	response.OK(w, meHistoryListDTO{Items: out, AvailableYears: years})
}

type meVisitSectionDTO struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type meVisitServiceDTO struct {
	BillDetID     int64    `json:"fm_billdet_id"`
	BillID        int64    `json:"fm_bill_id"`
	Name          string   `json:"name"`
	Quantity      float64  `json:"quantity"`
	TotalPrice    *float64 `json:"total_price"`
	PriceToPay    *float64 `json:"price_to_pay"`
	PaymentStatus string   `json:"payment_status"`
	IsPaid        bool     `json:"is_paid"`
	PaymentLabel  string   `json:"payment_label"`
}

type meVisitReferralDTO struct {
	PatdirecID  int64  `json:"patdirec_id"`
	Text        string `json:"text"`
	StatusLabel string `json:"status_label"`
	CreatedAt   string `json:"created_at,omitempty"`
	ReadyAt     string `json:"ready_at,omitempty"`
	ResultText  string `json:"result_text,omitempty"`
}

type meVisitResultDTO struct {
	PlanningID    int64                `json:"planning_id"`
	MotconsuID    int64                `json:"motconsu_id,omitempty"`
	StartsAt      string               `json:"starts_at"`
	Branch        *meBranchDTO         `json:"branch,omitempty"`
	Doctor        *meDoctorDTO         `json:"doctor,omitempty"`
	ExamName      *string              `json:"exam_name,omitempty"`
	Arrived       bool                 `json:"arrived"`
	HasProtocol   bool                 `json:"has_protocol"`
	ProtocolLabel string               `json:"protocol_label,omitempty"`
	SummaryText   string               `json:"summary_text,omitempty"`
	Sections      []meVisitSectionDTO  `json:"sections,omitempty"`
	Services      []meVisitServiceDTO  `json:"services"`
	Referrals     []meVisitReferralDTO `json:"referrals"`
	EmptyMessage  string               `json:"empty_message,omitempty"`
}

func (h MeHandler) VisitResult(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	planningID, err := strconv.ParseInt(r.PathValue("planning_id"), 10, 64)
	if err != nil || planningID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "planning_id")
		return
	}
	row, err := h.Svc.MeVisitResult(r.Context(), pid, planningID)
	if err != nil {
		if errors.Is(err, repo.ErrVisitNotFound) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Запись не найдена")
			return
		}
		if h.Logger != nil {
			class := "visit_read"
			if errors.Is(err, repo.ErrVisitSchema) {
				class = "schema_read"
			}
			h.Logger.Error("me visit result failed", "class", class, "patient_id", pid, "planning_id", planningID)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	// Same visibility as history list: configured waitlist exam ids are not patient visits.
	if repo.IsWaitlistExam(row.ExamName, row.PlExamID, h.WaitlistExamIDs) {
		response.Error(w, http.StatusNotFound, "NOT_FOUND", "Запись не найдена")
		return
	}
	out := meVisitResultDTO{
		PlanningID:    row.PlanningID,
		MotconsuID:    row.MotconsuID,
		StartsAt:      row.StartsAt,
		Arrived:       row.Arrived,
		HasProtocol:   row.HasProtocol,
		ProtocolLabel: row.ProtocolLabel,
		SummaryText:   row.SummaryText,
		Services:      []meVisitServiceDTO{},
		Referrals:     []meVisitReferralDTO{},
	}
	if row.BranchID > 0 || row.BranchCode != "" {
		out.Branch = &meBranchDTO{ID: row.BranchID, Name: row.BranchCode}
	}
	if row.DoctorName != "" {
		out.Doctor = &meDoctorDTO{Name: row.DoctorName}
	}
	if row.ExamName != "" {
		ex := row.ExamName
		out.ExamName = &ex
	}
	if len(row.Sections) > 0 {
		out.Sections = make([]meVisitSectionDTO, 0, len(row.Sections))
		for _, section := range row.Sections {
			text := strings.TrimSpace(section.Text)
			if text == "" {
				continue
			}
			out.Sections = append(out.Sections, meVisitSectionDTO{
				Key:   section.Key,
				Title: section.Title,
				Text:  text,
			})
		}
	}
	if !row.HasProtocol || strings.TrimSpace(row.SummaryText) == "" || len(out.Sections) == 0 {
		out.EmptyMessage = "Результат приёма пока не заполнен в медицинской карте."
		out.Sections = nil
	}
	if len(row.Services) > 0 {
		out.Services = make([]meVisitServiceDTO, 0, len(row.Services))
		for _, svc := range row.Services {
			out.Services = append(out.Services, meVisitServiceDTO{
				BillDetID:     svc.BillDetID,
				BillID:        svc.BillID,
				Name:          svc.Name,
				Quantity:      svc.Quantity,
				TotalPrice:    svc.TotalPrice,
				PriceToPay:    svc.PriceToPay,
				PaymentStatus: svc.PaymentStatus,
				IsPaid:        svc.IsPaid,
				PaymentLabel:  svc.PaymentLabel,
			})
		}
	}
	if len(row.Referrals) > 0 {
		out.Referrals = make([]meVisitReferralDTO, 0, len(row.Referrals))
		for _, ref := range row.Referrals {
			out.Referrals = append(out.Referrals, meVisitReferralDTO{
				PatdirecID:  ref.PatdirecID,
				Text:        ref.Text,
				StatusLabel: ref.StatusLabel,
				CreatedAt:   ref.CreatedAt,
				ReadyAt:     ref.ReadyAt,
				ResultText:  ref.ResultText,
			})
		}
	}
	response.OK(w, out)
}

func (h MeHandler) ChartResult(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	motconsuID, err := strconv.ParseInt(r.PathValue("motconsu_id"), 10, 64)
	if err != nil || motconsuID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "motconsu_id")
		return
	}
	row, err := h.Svc.MeChartResult(r.Context(), pid, motconsuID)
	if err != nil {
		if errors.Is(err, repo.ErrVisitNotFound) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Запись не найдена")
			return
		}
		if h.Logger != nil {
			h.Logger.Error("me chart result failed", "class", "visit_read", "patient_id", pid)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := meVisitResultDTO{
		PlanningID:    row.PlanningID,
		MotconsuID:    row.MotconsuID,
		StartsAt:      row.StartsAt,
		Arrived:       row.Arrived,
		HasProtocol:   row.HasProtocol,
		ProtocolLabel: row.ProtocolLabel,
		SummaryText:   row.SummaryText,
		Services:      []meVisitServiceDTO{},
		Referrals:     []meVisitReferralDTO{},
	}
	if row.DoctorName != "" {
		out.Doctor = &meDoctorDTO{Name: row.DoctorName}
	}
	if row.ExamName != "" {
		ex := row.ExamName
		out.ExamName = &ex
	}
	if len(row.Sections) > 0 {
		out.Sections = make([]meVisitSectionDTO, 0, len(row.Sections))
		for _, section := range row.Sections {
			text := strings.TrimSpace(section.Text)
			if text == "" {
				continue
			}
			out.Sections = append(out.Sections, meVisitSectionDTO{Key: section.Key, Title: section.Title, Text: text})
		}
	}
	if !row.HasProtocol || strings.TrimSpace(row.SummaryText) == "" || len(out.Sections) == 0 {
		out.EmptyMessage = "Результат приёма пока не заполнен в медицинской карте."
		out.Sections = nil
	}
	response.OK(w, out)
}

func (h MeHandler) Cards(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	rows, err := h.Svc.MeCards(r.Context(), pid)
	if err != nil {
		if h.Logger != nil {
			h.Logger.Error("me cards failed", "class", "card_read", "patient_id", pid)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	if rows == nil {
		rows = []Candidate{}
	}
	response.OK(w, rows)
}

type meHistoryListDTO struct {
	Items          any   `json:"items"`
	AvailableYears []int `json:"available_years"`
}

func parseVisitWindow(fromRaw, toRaw, yearRaw string, now time.Time) (time.Time, time.Time, error) {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		loc = time.FixedZone("MSK", 3*3600)
	}
	today := now.In(loc)
	to := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, loc)
	from := time.Date(1900, 1, 1, 0, 0, 0, 0, loc)
	if y := strings.TrimSpace(yearRaw); y != "" {
		n, nerr := strconv.Atoi(y)
		if nerr != nil || n < 1900 || n > 2100 {
			return time.Time{}, time.Time{}, fmt.Errorf("year: формат YYYY")
		}
		from = time.Date(n, 1, 1, 0, 0, 0, 0, loc)
		to = time.Date(n, 12, 31, 0, 0, 0, 0, loc)
		return from, to, nil
	}
	if strings.TrimSpace(fromRaw) != "" {
		from, err = time.ParseInLocation("2006-01-02", fromRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("from: формат YYYY-MM-DD")
		}
	}
	if strings.TrimSpace(toRaw) != "" {
		to, err = time.ParseInLocation("2006-01-02", toRaw, loc)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("to: формат YYYY-MM-DD")
		}
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("to раньше from")
	}
	return from, to, nil
}

func yearsFromVisitDTOs(items []mePlanningDTO) []int {
	seen := map[int]struct{}{}
	for _, it := range items {
		if len(it.StartsAt) >= 4 {
			if y, err := strconv.Atoi(it.StartsAt[:4]); err == nil && y >= 1900 {
				seen[y] = struct{}{}
			}
		}
	}
	return sortedYears(seen)
}

func sortedYears(seen map[int]struct{}) []int {
	out := make([]int, 0, len(seen))
	for y := range seen {
		out = append(out, y)
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] > out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (h MeHandler) LabPanels(w http.ResponseWriter, r *http.Request) {
	pid, ok := middleware.PatientIDFromContext(r.Context())
	if !ok {
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	daysBack := 0
	if s := r.URL.Query().Get("days_back"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 36500 {
			response.Error(w, http.StatusBadRequest, "VALIDATION", "days_back должен быть числом 0..36500")
			return
		}
		daysBack = n
	}
	rows, err := h.Svc.LabPanels(r.Context(), strconv.FormatInt(pid, 10), daysBack)
	if err != nil {
		h.Logger.Error("me lab panels failed", "class", "lab_read", "patient_id", pid)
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
	seen := map[int]struct{}{}
	filtered := make([]repo.LabPanel, 0, len(rows))
	for _, row := range rows {
		y := yearFromStamp(row.ReadyAt)
		if y == 0 {
			y = yearFromStamp(row.OrderedAt)
		}
		if y > 0 {
			seen[y] = struct{}{}
		}
		if yearFilter == 0 || y == yearFilter {
			filtered = append(filtered, row)
		}
	}
	response.OK(w, meHistoryListDTO{Items: filtered, AvailableYears: sortedYears(seen)})
}

func yearFromStamp(s string) int {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0
	}
	n, err := strconv.Atoi(s[:4])
	if err != nil {
		return 0
	}
	return n
}
