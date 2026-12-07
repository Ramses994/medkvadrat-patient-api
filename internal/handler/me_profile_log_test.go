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

	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/repo"
)

const profileStoreMarker = "profile-store-marker-9c2e"

type profileErrSvc struct{ fakeMeSvc }

func (profileErrSvc) MeProfile(ctx context.Context, patientID int64) (repo.Profile, error) {
	return repo.Profile{}, errors.New("mssql: " + profileStoreMarker + " login secret for patient card")
}

func TestProfile_DBErrorLogHasNoRaw(t *testing.T) {
	var buf bytes.Buffer
	h := MeHandler{Svc: profileErrSvc{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	r := httptest.NewRequest(http.MethodGet, "/api/me/profile", nil)
	r = r.WithContext(middleware.WithPatientID(r.Context(), 1548055))
	w := httptest.NewRecorder()
	h.Profile(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("code=%d", w.Code)
	}
	logText := buf.String()
	for _, leak := range []string{profileStoreMarker, "secret", "mssql"} {
		if strings.Contains(logText, leak) || strings.Contains(w.Body.String(), leak) {
			t.Fatalf("leak %q log=%s body=%s", leak, logText, w.Body.String())
		}
	}
	if !strings.Contains(logText, "profile_read") || !strings.Contains(logText, "patient_id=1548055") {
		t.Fatalf("log %s", logText)
	}
}
