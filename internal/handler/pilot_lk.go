package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilotlk"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/response"
)

// PilotLKHandler manages web LK whitelist (AUTH_PILOT_WHITELIST + SQLite).
type PilotLKHandler struct {
	Store     *pilotlk.Store
	EnvPhones []string
	Patient   *repo.PatientRepo
	Logger    *slog.Logger
}

type pilotLKEntryDTO struct {
	Phone     string `json:"phone"`
	PatientID int64  `json:"patient_id,omitempty"`
	FromEnv   bool   `json:"from_env"`
	Comment   string `json:"comment"`
	Source    string `json:"source"`
	FullName  string `json:"full_name,omitempty"`
}

func (h PilotLKHandler) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	entries, err := h.Store.ListMerged(r.Context(), h.EnvPhones)
	if err != nil {
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
		return
	}
	out := make([]pilotLKEntryDTO, 0, len(entries))
	for _, e := range entries {
		dto := pilotLKEntryDTO{
			Phone:     e.Phone,
			PatientID: e.PatientID,
			FromEnv:   e.FromEnv,
			Comment:   e.Comment,
			Source:    e.Source,
		}
		if e.PatientID > 0 && h.Patient != nil {
			if card, err := h.Patient.PilotPatientByID(r.Context(), e.PatientID); err == nil {
				dto.FullName = card.FullName
			}
		}
		out = append(out, dto)
	}
	payload := map[string]any{
		"participants": out,
		"note":         "Допуск к веб-ЛК. Записи из AUTH_PILOT_WHITELIST помечены «из настроек сервера» и не удаляются из UI.",
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" {
		hits, err := h.search(r, q)
		if err != nil {
			if h.Logger != nil {
				h.Logger.Error("pilot lk search failed", "class", "pilot_lk_lookup_failed")
			}
			response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
			return
		}
		payload["search"] = hits
	}
	response.OK(w, payload)
}

func (h PilotLKHandler) Create(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректное тело")
		return
	}
	var req struct {
		Phone     string `json:"phone"`
		PatientID int64  `json:"patient_id"`
		Comment   string `json:"comment"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		response.Error(w, http.StatusBadRequest, "VALIDATION", "Некорректный JSON")
		return
	}
	phone := repo.NormalizePhone(req.Phone)
	if phone == "" && req.PatientID > 0 && h.Patient != nil {
		if p, err := h.Patient.PilotPhoneByPatientID(r.Context(), req.PatientID); err == nil {
			phone = p
		}
	}
	if err := h.Store.Add(r.Context(), phone, req.PatientID, req.Comment, actor); err != nil {
		h.writeErr(w, err)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("pilot lk add", "patient_id", req.PatientID, "actor", actor.Login)
	}
	response.OK(w, map[string]any{"ok": true})
}

func (h PilotLKHandler) Delete(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	phone := repo.NormalizePhone(r.PathValue("phone"))
	if err := h.Store.Delete(r.Context(), phone, h.EnvPhones); err != nil {
		h.writeErr(w, err)
		return
	}
	if h.Logger != nil {
		h.Logger.Info("pilot lk delete", "actor", actor.Login)
	}
	response.OK(w, map[string]any{"ok": true})
}

func (h PilotLKHandler) search(r *http.Request, q string) ([]map[string]any, error) {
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
		card, e := h.Patient.PilotPatientByID(r.Context(), id)
		if e != nil {
			if errors.Is(e, sql.ErrNoRows) {
				return []map[string]any{}, nil
			}
			return nil, e
		}
		cards = []repo.PilotPatientCard{card}
	} else {
		cards, err = h.Patient.PilotPatientsByPhone(r.Context(), phone)
		if err != nil {
			return nil, err
		}
	}
	out := make([]map[string]any, 0, len(cards))
	for _, c := range cards {
		item := map[string]any{
			"patient_id": c.PatientID,
			"full_name":  c.FullName,
			"birth_year": c.BirthYear,
		}
		if phone != "" {
			item["phone"] = phone
		}
		out = append(out, item)
	}
	return out, nil
}

func (h PilotLKHandler) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, pilotlk.ErrFromEnv):
		response.Error(w, http.StatusConflict, "FROM_ENV", "Запись из настроек сервера нельзя удалить")
	case errors.Is(err, pilotlk.ErrNotFound):
		response.Error(w, http.StatusNotFound, "NOT_FOUND", "Не найдено")
	case errors.Is(err, pilotlk.ErrInvalidPhone):
		response.Error(w, http.StatusBadRequest, "VALIDATION", "phone")
	default:
		response.Error(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка")
	}
}
