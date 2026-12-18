package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

type countingSearch struct {
	calls int
}

func (c *countingSearch) PatientSearch(context.Context, string) ([]repo.PatientInfo, error) {
	c.calls++
	return nil, nil
}

func (c *countingSearch) LabResults(context.Context, string, int) ([]repo.LabResult, error) {
	return nil, nil
}

func (c *countingSearch) LabPanels(context.Context, string, int) ([]repo.LabPanel, error) {
	return nil, nil
}

func TestPatientSearch_InvalidPhoneDoesNotQuery(t *testing.T) {
	for _, phone := range []string{"", "abc"} {
		svc := &countingSearch{}
		h := PatientHandler{Svc: svc, Logger: slog.New(slog.DiscardHandler)}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/patients/search", strings.NewReader(`{"phone":"`+phone+`"}`))
		h.Search(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"VALIDATION"`) {
			t.Fatalf("phone %q: %d %s", phone, w.Code, w.Body.String())
		}
		if svc.calls != 0 {
			t.Fatalf("phone %q queried the clinic %d times", phone, svc.calls)
		}
	}
}

type phonesSearch struct{}

func (phonesSearch) PatientSearch(context.Context, string) ([]repo.PatientInfo, error) {
	return []repo.PatientInfo{{
		PatientID: 101,
		FullName:  "Тест Тест",
		Phone:     "79990000011",
		Phones:    []string{"79990000011", "79990000022"},
	}}, nil
}

func (phonesSearch) LabResults(context.Context, string, int) ([]repo.LabResult, error) {
	return nil, nil
}

func (phonesSearch) LabPanels(context.Context, string, int) ([]repo.LabPanel, error) {
	return nil, nil
}

func TestPatientSearch_ReturnsContactPhones(t *testing.T) {
	h := PatientHandler{Svc: phonesSearch{}, Logger: slog.New(slog.DiscardHandler)}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/patients/search", strings.NewReader(`{"phone":"79990000011"}`))
	h.Search(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var body struct {
		Success bool `json:"success"`
		Data    []struct {
			PatientID int      `json:"patient_id"`
			Phones    []string `json:"phones"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("json_class=%t", err != nil)
	}
	if !body.Success || len(body.Data) != 1 || body.Data[0].PatientID != 101 || len(body.Data[0].Phones) != 2 {
		t.Fatalf("payload patients=%d", len(body.Data))
	}
	if body.Data[0].Phones[0] != "79990000011" || body.Data[0].Phones[1] != "79990000022" {
		t.Fatal("phones mismatch")
	}
}
