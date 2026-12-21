package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
)

type cardsMeSvc struct {
	fakeMeSvc
}

func (cardsMeSvc) MeCards(ctx context.Context, patientID int64) ([]Candidate, error) {
	if patientID != 11 {
		return []Candidate{}, nil
	}
	return []Candidate{
		{PatientID: 11, Label: "Профиль 1"},
		{PatientID: 22, Label: "Профиль 2"},
	}, nil
}

func TestCards_ListsSamePhoneProfiles(t *testing.T) {
	h := MeHandler{Svc: cardsMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/cards", nil)
	r = r.WithContext(middleware.WithPatientID(r.Context(), 11))
	w := httptest.NewRecorder()
	h.Cards(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Data []Candidate `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data) != 2 {
		t.Fatalf("cards=%v", env.Data)
	}
}

func TestCards_RequiresSession(t *testing.T) {
	h := MeHandler{Svc: cardsMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/cards", nil)
	w := httptest.NewRecorder()
	h.Cards(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", w.Code)
	}
}
