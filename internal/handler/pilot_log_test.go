package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func TestPilotList_SearchErrorDoesNotLogDriverText(t *testing.T) {
	sqlDB, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-log.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := store.Migrate(context.Background(), sqlDB); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	h := PilotHandler{
		Store:  pilot.New(sqlDB),
		Logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
		searchFn: func(context.Context, string) ([]pilotCardDTO, error) {
			return nil, errors.New("mssql: +79991234567 otp-654321 confidential")
		},
	}
	req := httptest.NewRequest(http.MethodGet, "/dashboard/pilot?q=123", nil)
	req = req.WithContext(staff.WithPrincipal(req.Context(), staff.Principal{
		ID: 1, Login: "admin", Role: staff.RoleAdmin, SessionVersion: 1,
	}))
	rr := httptest.NewRecorder()
	h.List(rr, req)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	out := logBuf.String()
	if !strings.Contains(out, "pilot_medialog_lookup_failed") {
		t.Fatalf("missing class: %q", out)
	}
	for _, bad := range []string{"79991234567", "654321", "mssql:", "confidential"} {
		if strings.Contains(out, bad) {
			t.Fatalf("sensitive %q leaked: %q", bad, out)
		}
	}
}
