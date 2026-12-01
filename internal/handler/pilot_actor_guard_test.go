package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/db"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/pilot"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/staff"
	"github.com/medkvadrat/medkvadrat-patient-api/internal/store"
)

func TestPilotCreateRejectsBumpedSession(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-guard.db"))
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
		ActorID: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	pilotStore := pilot.New(sqlite)
	if _, err := pilotStore.Add(ctx, 55, "admin", admin.ID, admin.SessionVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlite.ExecContext(ctx, `UPDATE staff_users SET session_version = session_version + 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	h := PilotHandler{Store: pilotStore}
	principal := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	body, _ := json.Marshal(map[string]int64{"patient_id": 66})
	req := httptest.NewRequest(http.MethodPost, "/dashboard/pilot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(staff.WithPrincipal(req.Context(), principal))
	rr := httptest.NewRecorder()
	h.Create(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	var n int
	if err := sqlite.QueryRowContext(ctx, `SELECT COUNT(*) FROM pilot_bot_patients WHERE patient_id = 66`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("row inserted: n=%d err=%v", n, err)
	}
}

func TestPilotPatchPausedAtAuthzDoesNotMutateAfterSessionBump(t *testing.T) {
	ctx := context.Background()
	sqlite, err := db.OpenSQLite(filepath.Join(t.TempDir(), "pilot-pause.db"))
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
	pilotStore := pilot.New(sqlite)
	if _, err := pilotStore.Add(ctx, 80, "admin", admin.ID, admin.SessionVersion); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	var entered sync.WaitGroup
	entered.Add(1)
	h := PilotHandler{Store: pilotStore, AfterAuthz: func() {
		entered.Done()
		<-gate
	}}
	principal := staff.Principal{ID: admin.ID, Login: admin.Login, Role: staff.RoleAdmin, All: true, SessionVersion: admin.SessionVersion}
	dis := true
	body, _ := json.Marshal(map[string]bool{"notifications_disabled": dis})
	req := httptest.NewRequest(http.MethodPatch, "/dashboard/pilot/80", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("patient_id", "80")
	req = req.WithContext(staff.WithPrincipal(req.Context(), principal))
	done := make(chan int)
	go func() {
		rr := httptest.NewRecorder()
		h.Patch(rr, req)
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
	var flag int
	if err := sqlite.QueryRowContext(ctx, `SELECT notifications_disabled FROM pilot_bot_patients WHERE patient_id = 80`).Scan(&flag); err != nil || flag != 0 {
		t.Fatalf("notifications_disabled=%d err=%v", flag, err)
	}
}