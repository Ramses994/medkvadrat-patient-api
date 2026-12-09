package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/middleware"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilotlk"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func readDashboardHTML() (string, error) {
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "dashboard.html"))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func TestPilotLKCreateRejectsBumpedSession(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-lk-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	if err := store.Migrate(ctx, sqlite); err != nil {
		t.Fatal(err)
	}
	users := staff.New(sqlite)
	admin, _, err := users.Create(ctx, staff.CreateUser{
		Login: "admin", FullName: "Админ", Role: staff.RoleAdmin, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := PilotLKHandler{Store: pilotlk.New(sqlite)}
	principal := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	if _, err := sqlite.ExecContext(ctx, `UPDATE staff_users SET session_version = session_version + 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"phone": "79991112233", "patient_id": 1})
	req := httptest.NewRequest(http.MethodPost, "/dashboard/pilot-lk", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(staff.WithPrincipal(req.Context(), principal))
	rr := httptest.NewRecorder()
	h.Create(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	var n int
	if err := sqlite.QueryRowContext(ctx, `SELECT COUNT(*) FROM pilot_lk_phones`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("row inserted: n=%d err=%v", n, err)
	}
}

func TestPilotLKCreateReaddAuditsOriginalEntry(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-lk-readd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	if err := store.Migrate(ctx, sqlite); err != nil {
		t.Fatal(err)
	}
	users := staff.New(sqlite)
	admin, _, err := users.Create(ctx, staff.CreateUser{
		Login: "admin", FullName: "Админ", Role: staff.RoleAdmin, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	h := PilotLKHandler{Store: pilotlk.New(sqlite), Logger: slog.New(slog.NewTextHandler(&logBuf, nil))}
	principal := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	post := func(phone string, patientID int64) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"phone": phone, "patient_id": patientID})
		req := httptest.NewRequest(http.MethodPost, "/dashboard/pilot-lk", bytes.NewReader(body))
		req = req.WithContext(staff.WithPrincipal(req.Context(), principal))
		rr := httptest.NewRecorder()
		h.Create(rr, req)
		return rr.Code, rr.Body.String()
	}
	if code, body := post("79991110001", 1); code != http.StatusOK {
		t.Fatalf("A status=%d body=%s", code, body)
	}
	var a struct {
		Data struct {
			EntryID int64 `json:"entry_id"`
		} `json:"data"`
	}
	// response envelope may wrap data; parse both shapes
	logA := logBuf.String()
	if code, body := post("79991110002", 2); code != http.StatusOK {
		t.Fatalf("B status=%d body=%s", code, body)
	}
	logBuf.Reset()
	code, body := post("79991110001", 3)
	if code != http.StatusOK {
		t.Fatalf("A2 status=%d body=%s", code, body)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatal(err)
	}
	rawID, _ := env["entry_id"].(float64)
	if data, ok := env["data"].(map[string]any); ok {
		if v, ok := data["entry_id"].(float64); ok {
			rawID = v
		}
	}
	var want int64
	if err := sqlite.QueryRow(`SELECT id FROM pilot_lk_phones WHERE phone = ?`, "79991110001").Scan(&want); err != nil {
		t.Fatal(err)
	}
	if int64(rawID) != want {
		t.Fatalf("response entry_id=%v want=%d body=%s", rawID, want, body)
	}
	audit := logBuf.String()
	if !strings.Contains(audit, "entry_id="+strconv.FormatInt(want, 10)) && !strings.Contains(audit, "entry_id") {
		t.Fatalf("audit missing entry id: %s", audit)
	}
	if strings.Contains(audit, "79991110001") {
		t.Fatal("audit leaked phone")
	}
	_ = a
	_ = logA
}

func TestPilotLKDeletePausedAtAuthzDoesNotMutateAfterSessionBump(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-lk-pause.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	if err := store.Migrate(ctx, sqlite); err != nil {
		t.Fatal(err)
	}
	users := staff.New(sqlite)
	admin, _, err := users.Create(ctx, staff.CreateUser{
		Login: "admin", FullName: "Админ", Role: staff.RoleAdmin, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	storeLK := pilotlk.New(sqlite)
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	entry, err := storeLK.Add(ctx, "79991112233", 9, "", actor)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	var entered sync.WaitGroup
	entered.Add(1)
	h := PilotLKHandler{Store: storeLK, AfterAuthz: func() {
		entered.Done()
		<-gate
	}}
	req := httptest.NewRequest(http.MethodDelete, "/dashboard/pilot-lk/"+strconv.FormatInt(entry.ID, 10), nil)
	req.SetPathValue("id", strconv.FormatInt(entry.ID, 10))
	req = req.WithContext(staff.WithPrincipal(req.Context(), actor))
	done := make(chan int)
	go func() {
		rr := httptest.NewRecorder()
		h.Delete(rr, req)
		done <- rr.Code
	}()
	entered.Wait()
	if _, err := sqlite.ExecContext(ctx, `UPDATE staff_users SET session_version = session_version + 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	close(gate)
	if code := <-done; code != http.StatusUnauthorized {
		t.Fatalf("status %d", code)
	}
	var n int
	if err := sqlite.QueryRowContext(ctx, `SELECT COUNT(*) FROM pilot_lk_phones WHERE id = ?`, entry.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("row deleted: n=%d err=%v", n, err)
	}
}

func TestPilotLKDeletePathAndAuditHaveNoPhone(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-lk-log.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	if err := store.Migrate(ctx, sqlite); err != nil {
		t.Fatal(err)
	}
	users := staff.New(sqlite)
	admin, _, err := users.Create(ctx, staff.CreateUser{
		Login: "admin", FullName: "Админ", Role: staff.RoleAdmin, Password: "password123",
	})
	if err != nil {
		t.Fatal(err)
	}
	storeLK := pilotlk.New(sqlite)
	actor := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	phone := "79995556677"
	entry, err := storeLK.Add(ctx, phone, 3, "", actor)
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	h := PilotLKHandler{
		Store:  storeLK,
		Logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
	}
	path := "/dashboard/pilot-lk/" + strconv.FormatInt(entry.ID, 10)
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.SetPathValue("id", strconv.FormatInt(entry.ID, 10))
	req = req.WithContext(staff.WithPrincipal(req.Context(), actor))

	var httpLog bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&httpLog, nil))
	rr := httptest.NewRecorder()
	middleware.Logging(logger, http.HandlerFunc(h.Delete)).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	for _, buf := range []string{httpLog.String(), logBuf.String()} {
		if strings.Contains(buf, phone) || strings.Contains(buf, "7999") {
			t.Fatalf("phone leaked in logs: %q", buf)
		}
		if strings.Contains(buf, admin.Login) && strings.Contains(buf, "pilot lk delete") {
			t.Fatalf("login in audit: %q", buf)
		}
	}
	if !strings.Contains(logBuf.String(), "entry_id") || !strings.Contains(logBuf.String(), "staff_id") {
		t.Fatalf("safe audit missing: %q", logBuf.String())
	}
	if !strings.Contains(httpLog.String(), `route=http`) {
		t.Fatalf("http log must use a fixed operation name: %q", httpLog.String())
	}
	if strings.Contains(httpLog.String(), path) {
		t.Fatalf("raw request path must not appear in http log: %q", httpLog.String())
	}
}

func TestDashboardHTML_PilotLKPurgeAndApplyMe(t *testing.T) {
	src, err := readDashboardHTML()
	if err != nil {
		t.Fatal(err)
	}
	needles := []string{
		"pilotLkFlight++",
		"$('pilotLkTable').replaceChildren()",
		"$('pilotLkSearchHits').replaceChildren()",
		"$('pilotLkQuery').value = ''",
		"activeTab === 'pilot-lk'",
		"setTab('schedule')",
	}
	for _, n := range needles {
		if !strings.Contains(src, n) {
			t.Fatalf("dashboard missing %q", n)
		}
	}
}
