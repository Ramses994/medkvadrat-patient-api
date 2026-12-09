package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

const visitStoreMarker = "visit-store-marker-4b8d"

type visitsErrSvc struct{ fakeMeSvc }

func (visitsErrSvc) MeVisits(context.Context, int64, time.Time, time.Time) ([]repo.PlanningVisit, error) {
	return nil, errors.New("mssql: " + visitStoreMarker + " history read failed")
}

func TestVisits_DBErrorLogHasNoRaw(t *testing.T) {
	var buf bytes.Buffer
	h := MeHandler{Svc: visitsErrSvc{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits?from=2026-01-01&to=2026-12-31", nil)
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.Visits(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("code=%d", w.Code)
	}
	logText := buf.String()
	for _, leak := range []string{visitStoreMarker, "mssql", "history read failed"} {
		if strings.Contains(logText, leak) || strings.Contains(w.Body.String(), leak) {
			t.Fatalf("leak %q log=%s body=%s", leak, logText, w.Body.String())
		}
	}
	if !strings.Contains(logText, "visit_read") || !strings.Contains(logText, "patient_id=1548055") {
		t.Fatalf("log %s", logText)
	}
}
