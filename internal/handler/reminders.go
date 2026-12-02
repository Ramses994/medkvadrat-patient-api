package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
)

const (
	reminderTimeLayout = "2006-01-02T15:04:05"
	reminderOutLayout  = "2006-01-02 15:04"
	maxReminderWindow  = 14 * 24 * time.Hour
	defaultReminderTo  = 72 * time.Hour
)

type RemindersService interface {
	RemindersDue(ctx context.Context, from, to time.Time, patientIDs []int64) ([]repo.DueReminder, error)
}

type RemindersHandler struct {
	Svc      RemindersService
	Consents ConsentReader
	Logger   *slog.Logger
	Now      func() time.Time
}

type dueReminderDTO struct {
	PlanningID        int64  `json:"planning_id"`
	PatientID         int64  `json:"patient_id"`
	PatientPhone      string `json:"patient_phone"`
	PatientName       string `json:"patient_name"`
	DoctorName        string `json:"doctor_name"`
	Service           string `json:"service"`
	ServiceID         int64  `json:"service_id"`
	IsWaitlist        bool   `json:"is_waitlist"`
	MessengerNotify   *int   `json:"messenger_notify"`
	BotConsentService string `json:"bot_consent_service"`
	NoSMSNotify       bool   `json:"no_sms_notify"`
	ApptVersion       string `json:"appt_version"`
	BranchID          int    `json:"branch_id"`
	BranchCode        string `json:"branch_code"`
	DateConsultation  string `json:"date_consultation"`
	Status            int    `json:"status"`
}

func (h RemindersHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now().In(moscowLocation())
}

func moscowLocation() *time.Location {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return time.FixedZone("MSK", 3*3600)
	}
	return loc
}

func parseReminderWindow(fromStr, toStr string, now time.Time) (time.Time, time.Time, error) {
	loc := moscowLocation()
	now = now.In(loc)

	var from, to time.Time
	var err error

	if fromStr == "" {
		from = now
	} else {
		from, err = time.ParseInLocation(reminderTimeLayout, fromStr, loc)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}

	if toStr == "" {
		to = now.Add(defaultReminderTo)
	} else {
		to, err = time.ParseInLocation(reminderTimeLayout, toStr, loc)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}

	if to.Before(from) {
		return time.Time{}, time.Time{}, errReminderRange
	}
	if to.Sub(from) > maxReminderWindow {
		return time.Time{}, time.Time{}, errReminderWindow
	}
	return from, to, nil
}

var (
	errReminderRange      = errValidation("from должен быть раньше to")
	errReminderWindow     = errValidation("окно не больше 14 дней")
	errReminderFormat     = errValidation("from/to: формат 2006-01-02T15:04:05")
	errReminderPatientIDs = errValidation("patient_ids: ожидается CSV положительных целых")
)

type errValidation string

func (e errValidation) Error() string { return string(e) }

func displayDoctorName(full string) string {
	full = strings.TrimSpace(full)
	if full == "" {
		return ""
	}
	return abbrevDoctorName(full)
}

func abbrevDoctorName(full string) string {
	parts := strings.Fields(strings.TrimSpace(full))
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	r := []rune(parts[1])
	if len(r) == 0 {
		return parts[0]
	}
	return parts[0] + " " + string(r[0]) + "."
}

func (h RemindersHandler) Due(w http.ResponseWriter, r *http.Request) {
	from, to, err := parseReminderWindow(r.URL.Query().Get("from"), r.URL.Query().Get("to"), h.now())
	if err != nil {
		switch {
		case err == errReminderRange, err == errReminderWindow:
			response.Error(w, http.StatusBadRequest, "VALIDATION", err.Error())
		default:
			response.Error(w, http.StatusBadRequest, "VALIDATION", errReminderFormat.Error())
		}
		return
	}

	patientIDs, err := repo.ParsePatientIDsCSV(r.URL.Query().Get("patient_ids"))
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", errReminderPatientIDs.Error())
		return
	}

	rows, err := h.Svc.RemindersDue(r.Context(), from, to, patientIDs)
	if err != nil {
		if h.Logger != nil {
			h.Logger.Error("reminders due failed", "err", err)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.PatientID
	}
	states, err := consentStates(r.Context(), h.Consents, ids)
	if err != nil {
		if h.Logger != nil {
			h.Logger.Error("bot consent states", "err", err)
		}
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}

	out := make([]dueReminderDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, dueReminderDTO{
			PlanningID:        row.PlanningID,
			PatientID:         row.PatientID,
			PatientPhone:      row.PatientPhone,
			PatientName:       row.PatientName,
			DoctorName:        displayDoctorName(row.DoctorName),
			Service:           row.Service,
			ServiceID:         row.ServiceID,
			IsWaitlist:        row.IsWaitlist,
			MessengerNotify:   row.MessengerNotify,
			BotConsentService: consentState(states, row.PatientID),
			NoSMSNotify:       row.NoSMSNotify,
			ApptVersion:       row.ApptVersion,
			BranchID:          row.BranchID,
			BranchCode:        row.BranchCode,
			DateConsultation:  row.DateConsultation.Format(reminderOutLayout),
			Status:            row.Status,
		})
	}
	response.OK(w, out)
}
