package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

type chartMeSvc struct {
	fakeMeSvc
	chartPID int64
	chartID  int64
}

func (s chartMeSvc) MeVisits(ctx context.Context, patientID int64, from, to time.Time) ([]repo.PlanningVisit, error) {
	if patientID != 22 {
		return []repo.PlanningVisit{}, nil
	}
	return []repo.PlanningVisit{{
		MotconsuID: 501, StartsAt: "2026-10-13 10:00", StartsAtFull: "2026-10-13 10:00:00",
		Arrived: 1, DoctorName: "Врач И.", ExamName: "Осмотр",
	}}, nil
}

func (s chartMeSvc) MeHistoryYears(ctx context.Context, patientID int64) ([]int, error) {
	if patientID != 22 {
		return []int{}, nil
	}
	return []int{2026}, nil
}

func (s chartMeSvc) MeCalendarMonth(ctx context.Context, patientID int64, year, month int) ([]repo.CalendarDay, error) {
	if patientID != 22 || year != 2026 || month != 10 {
		return []repo.CalendarDay{}, nil
	}
	return []repo.CalendarDay{{Date: "2026-10-13", Types: []string{"visit"}, Count: 1}}, nil
}

func (s chartMeSvc) MeChartResult(ctx context.Context, patientID, motconsuID int64) (repo.VisitResult, error) {
	if patientID != s.chartPID || motconsuID != s.chartID {
		return repo.VisitResult{}, repo.ErrVisitNotFound
	}
	return repo.VisitResult{MotconsuID: motconsuID, StartsAt: "2026-10-13 10:00", Arrived: true, HasProtocol: true}, nil
}

func TestVisits_SecondProfileChartHistoryNonEmpty(t *testing.T) {
	h := MeHandler{Svc: chartMeSvc{chartPID: 22, chartID: 501}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits", nil)
	r = r.WithContext(middleware.WithPatientID(r.Context(), 22))
	w := httptest.NewRecorder()
	h.Visits(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d", w.Code)
	}
	var env struct {
		Data struct {
			Items []mePlanningDTO `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data.Items) != 1 || env.Data.Items[0].MotconsuID != 501 {
		t.Fatalf("items=%+v", env.Data.Items)
	}
}

func TestCalendar_SecondProfileChartMonthNonEmpty(t *testing.T) {
	h := MeHandler{Svc: chartMeSvc{chartPID: 22, chartID: 501}}
	r := httptest.NewRequest(http.MethodGet, "/api/calendar?month=2026-10", nil)
	r = r.WithContext(middleware.WithPatientID(r.Context(), 22))
	w := httptest.NewRecorder()
	h.Calendar(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Data []calendarDayDTO `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data) != 1 || env.Data[0].Date != "2026-10-13" {
		t.Fatalf("days=%v", env.Data)
	}
}

func TestChartResult_ScopedToSessionPatient(t *testing.T) {
	h := MeHandler{Svc: chartMeSvc{chartPID: 22, chartID: 501}}
	r := httptest.NewRequest(http.MethodGet, "/api/me/charts/501/result", nil)
	r.SetPathValue("motconsu_id", "501")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 11))
	w := httptest.NewRecorder()
	h.ChartResult(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign chart must 404, code=%d", w.Code)
	}

	r = httptest.NewRequest(http.MethodGet, "/api/me/charts/501/result", nil)
	r.SetPathValue("motconsu_id", "501")
	r = r.WithContext(middleware.WithPatientID(r.Context(), 22))
	w = httptest.NewRecorder()
	h.ChartResult(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("owner chart code=%d body=%s", w.Code, w.Body.String())
	}
}
