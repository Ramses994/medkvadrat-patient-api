package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
)

func TestVisitResult_OK(t *testing.T) {
	h := MeHandler{Svc: fakeMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/11737097/result", nil)
	r.SetPathValue("planning_id", "11737097")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.VisitResult(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			PlanningID  int64  `json:"planning_id"`
			SummaryText string `json:"summary_text"`
			HasProtocol bool   `json:"has_protocol"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if !env.Success || env.Data.PlanningID != 11737097 || !env.Data.HasProtocol || env.Data.SummaryText == "" {
		t.Fatalf("%+v", env)
	}
}

func TestVisitResult_ACLForeignPlanning(t *testing.T) {
	h := MeHandler{Svc: fakeMeSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/1/result", nil)
	r.SetPathValue("planning_id", "1")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.VisitResult(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}
