package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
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

type visitBillingSvc struct{ fakeMeSvc }

func fptr(v float64) *float64 { return &v }

func (visitBillingSvc) MeVisitResult(ctx context.Context, patientID, planningID int64) (repo.VisitResult, error) {
	return repo.VisitResult{
		PlanningID:  planningID,
		StartsAt:    "2026-09-02 11:00",
		Arrived:     true,
		HasProtocol: true,
		SummaryText: "осмотр",
		Sections:    []repo.VisitSection{{Key: "exam", Title: "Осмотр", Text: "осмотр"}},
		Services: []repo.VisitService{{
			BillDetID: 1, BillID: 2, Name: "Криодеструкция бородавки", Quantity: 1,
			TotalPrice: fptr(2500), PriceToPay: fptr(0), PaymentStatus: "paid", IsPaid: true, PaymentLabel: "Оплачено",
		}},
		Referrals: []repo.VisitReferral{{
			PatdirecID: 77, Text: "ОАК", StatusLabel: "Создано", CreatedAt: "2026-07-08 10:00:00",
		}},
	}, nil
}

type visitNullMoneySvc struct{ fakeMeSvc }

func (visitNullMoneySvc) MeVisitResult(ctx context.Context, patientID, planningID int64) (repo.VisitResult, error) {
	due := 50.0
	return repo.VisitResult{
		PlanningID:  planningID,
		StartsAt:    "2026-09-02 11:00",
		Arrived:     true,
		HasProtocol: true,
		SummaryText: "осмотр",
		Sections:    []repo.VisitSection{{Key: "exam", Title: "Осмотр", Text: "осмотр"}},
		Services: []repo.VisitService{{
			BillDetID: 9, BillID: 2, Name: "Услуга без суммы", Quantity: 1,
			TotalPrice: nil, PriceToPay: &due, PaymentStatus: "unknown", IsPaid: false, PaymentLabel: "Статус оплаты неизвестен",
		}},
	}, nil
}

func TestVisitResult_ServicesAndReferralsJSON(t *testing.T) {
	h := MeHandler{Svc: visitBillingSvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/55/result", nil)
	r.SetPathValue("planning_id", "55")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.VisitResult(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, need := range []string{
		`"fm_billdet_id":1`, `"payment_status":"paid"`, `"is_paid":true`,
		`"patdirec_id":77`, `"status_label":"Создано"`,
	} {
		if !strings.Contains(body, need) {
			t.Fatalf("missing %s in %s", need, body)
		}
	}
	for _, leak := range []string{"%v", "%q", "@", "+7"} {
		if strings.Contains(body, leak) {
			t.Fatalf("leak %q", leak)
		}
	}
}

func TestVisitResult_NullServiceAmountsJSON(t *testing.T) {
	h := MeHandler{Svc: visitNullMoneySvc{}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/55/result", nil)
	r.SetPathValue("planning_id", "55")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.VisitResult(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, need := range []string{
		`"total_price":null`, `"price_to_pay":50`, `"payment_status":"unknown"`, `"is_paid":false`,
	} {
		if !strings.Contains(body, need) {
			t.Fatalf("missing %s in %s", need, body)
		}
	}
}
