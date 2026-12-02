package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
)

// PilotHandler serves the dashboard «Пилот» tab and internal bot policy.
type PilotHandler struct {
	Store  *pilot.Store
	Env    pilot.EnvAllowlists
	Patient *repo.PatientRepo
	Logger *slog.Logger
	// AfterAuthz runs after the HTTP admin check and before the store transaction (tests).
	AfterAuthz func()
	// searchFn overrides Medialog search in tests.
	searchFn func(ctx context.Context, q string) ([]pilotCardDTO, error)
}

type pilotCardDTO struct {
	PatientID int64  `json:"patient_id"`
	FullName  string `json:"full_name"`
	BirthYear int    `json:"birth_year,omitempty"`
	BirthDate string `json:"birth_date,omitempty"`
}

type pilotEntryDTO struct {
	PatientID             int64  `json:"patient_id"`
	FromEnv               bool   `json:"from_env"`
	AllowBotLink          bool   `json:"allow_bot_link"`
	AllowReminders        bool   `json:"allow_reminders"`
	NotificationsDisabled bool   `json:"notifications_disabled"`
	Comment               string `json:"comment"`
	Source                string `json:"source"`
	FullName              string `json:"full_name,omitempty"`
	BirthYear             int    `json:"birth_year,omitempty"`
}

func (h PilotHandler) env() pilot.EnvAllowlists {
	if h.Store == nil {
		return h.Env
	}
	return h.Env
}

func (h PilotHandler) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	entries, err := h.Store.ListMerged(r.Context(), h.env())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	ids := make([]int64, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.PatientID)
	}
	names := h.names(r.Context(), ids)
	out := make([]pilotEntryDTO, 0, len(entries))
	for _, e := range entries {
		dto := pilotEntryDTO{
			PatientID:             e.PatientID,
			FromEnv:               e.FromEnv,
			AllowBotLink:          e.AllowBotLink,
			AllowReminders:        e.AllowReminders,
			NotificationsDisabled: e.NotificationsDisabled,
			Comment:               e.Comment,
			Source:                e.Source,
		}
		if c, ok := names[e.PatientID]; ok {
			dto.FullName = c.FullName
			dto.BirthYear = c.BirthYear
		}
		out = append(out, dto)
	}
	payload := map[string]any{
		"participants": out,
		"note":         "Доступ в личный кабинет настраивается отдельно (AUTH_PILOT_WHITELIST).",
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" {
		hits, err := h.search(r.Context(), q)
		if err != nil {
			if h.Logger != nil {
				h.Logger.Error("pilot search failed", "class", "pilot_medialog_lookup_failed")
			}
			response.Error(w, http.StatusBadGateway, "INTERNAL", "Не удалось найти карточку")
			return
		}
		payload["search"] = hits
	}
	response.OK(w, payload)
}

func (h PilotHandler) Create(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if h.AfterAuthz != nil {
		h.AfterAuthz()
	}
	var body struct {
		PatientID int64 `json:"patient_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректный JSON")
		return
	}
	if body.PatientID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "patient_id обязателен")
		return
	}
	if h.Patient != nil {
		if _, err := h.Patient.PilotPatientByID(r.Context(), body.PatientID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				response.Error(w, http.StatusNotFound, "NOT_FOUND", "Карточка не найдена")
				return
			}
			response.Error(w, http.StatusBadGateway, "INTERNAL", "Не удалось проверить карточку")
			return
		}
	}
	entry, err := h.Store.Add(r.Context(), body.PatientID, actor.Login, actor.ID, actor.SessionVersion)
	if err != nil {
		h.writePilotErr(w, err)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("pilot participant added", "patient_id", body.PatientID, "staff_id", actor.ID)
	}
	response.OK(w, map[string]any{"participant": entry})
}

func (h PilotHandler) Patch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if h.AfterAuthz != nil {
		h.AfterAuthz()
	}
	patientID, err := strconv.ParseInt(r.PathValue("patient_id"), 10, 64)
	if err != nil || patientID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "patient_id")
		return
	}
	var body struct {
		NotificationsDisabled *bool   `json:"notifications_disabled"`
		Comment               *string `json:"comment"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректный JSON")
		return
	}
	if body.NotificationsDisabled == nil && body.Comment == nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Нет полей для изменения")
		return
	}
	entry, err := h.Store.Patch(r.Context(), patientID, pilot.Patch{
		NotificationsDisabled: body.NotificationsDisabled,
		Comment:               body.Comment,
	}, actor.Login, h.env(), actor.ID, actor.SessionVersion)
	if err != nil {
		if errors.Is(err, pilot.ErrNotFound) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Участник не найден")
			return
		}
		h.writePilotErr(w, err)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("pilot participant patched", "patient_id", patientID, "staff_id", actor.ID)
	}
	response.OK(w, map[string]any{"participant": entry})
}

func (h PilotHandler) Delete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if h.AfterAuthz != nil {
		h.AfterAuthz()
	}
	patientID, err := strconv.ParseInt(r.PathValue("patient_id"), 10, 64)
	if err != nil || patientID <= 0 {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "patient_id")
		return
	}
	if err := h.Store.Delete(r.Context(), patientID, h.env(), actor.ID, actor.SessionVersion); err != nil {
		if errors.Is(err, pilot.ErrFromEnv) {
			response.Error(w, http.StatusConflict, "FROM_ENV", "Запись из настроек сервера нельзя удалить")
			return
		}
		if errors.Is(err, pilot.ErrNotFound) {
			response.Error(w, http.StatusNotFound, "NOT_FOUND", "Участник не найден")
			return
		}
		h.writePilotErr(w, err)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("pilot participant removed", "patient_id", patientID, "staff_id", actor.ID)
	}
	response.OK(w, map[string]any{"explicit_remove": true, "patient_id": patientID})
}

func (h PilotHandler) BotPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pol, err := h.Store.BotPolicy(r.Context(), h.env())
	if err != nil {
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	response.OK(w, pol)
}

func (h PilotHandler) search(ctx context.Context, q string) ([]pilotCardDTO, error) {
	if h.searchFn != nil {
		return h.searchFn(ctx, q)
	}
	if h.Patient == nil {
		return nil, nil
	}
	id, phone, ok := repo.ParsePilotQuery(q)
	if !ok {
		return nil, nil
	}
	var cards []repo.PilotPatientCard
	var err error
	if id > 0 {
		card, e := h.Patient.PilotPatientByID(ctx, id)
		if e != nil {
			if errors.Is(e, sql.ErrNoRows) {
				return []pilotCardDTO{}, nil
			}
			return nil, e
		}
		cards = []repo.PilotPatientCard{card}
	} else {
		cards, err = h.Patient.PilotPatientsByPhone(ctx, phone)
		if err != nil {
			return nil, err
		}
	}
	out := make([]pilotCardDTO, 0, len(cards))
	for _, c := range cards {
		out = append(out, pilotCardDTO{
			PatientID: c.PatientID,
			FullName:  c.FullName,
			BirthYear: c.BirthYear,
			BirthDate: c.BirthDate,
		})
	}
	return out, nil
}

func (h PilotHandler) writePilotErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, staff.ErrSessionInvalid):
		response.Error(w, http.StatusUnauthorized, "UNAUTHORIZED", "Требуется вход")
	case errors.Is(err, staff.ErrNotAdmin):
		response.Error(w, http.StatusForbidden, "FORBIDDEN", "Только для администратора")
	default:
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
}

func (h PilotHandler) names(ctx context.Context, ids []int64) map[int64]repo.PilotPatientCard {
	out := map[int64]repo.PilotPatientCard{}
	if h.Patient == nil {
		return out
	}
	for _, id := range ids {
		card, err := h.Patient.PilotPatientByID(ctx, id)
		if err != nil {
			continue
		}
		out[id] = card
	}
	return out
}
