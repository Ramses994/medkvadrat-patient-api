package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecover_DashboardPanicIs500(t *testing.T) {
	h := Recover(slog.New(slog.DiscardHandler), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("dashboard")
	}))
	r := httptest.NewRequest(http.MethodGet, "/dashboard/waitlist", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Внутренняя ошибка") {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestRecover_LogHasNoPanicValue(t *testing.T) {
	const marker = "panic-marker-7c1e"
	var buf bytes.Buffer
	h := Recover(slog.New(slog.NewTextHandler(&buf, nil)), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(marker)
	}))
	r := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	logText := buf.String()
	if strings.Contains(logText, marker) {
		t.Fatalf("panic value leaked into log: %s", logText)
	}
	if !strings.Contains(logText, "class=panic") {
		t.Fatalf("recover must log a fixed class: %s", logText)
	}
}
