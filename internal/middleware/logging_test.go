package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogging_OmitsRawPathMarker(t *testing.T) {
	const marker = "leak-path-marker-9f3a"
	var buf bytes.Buffer
	h := Logging(slog.New(slog.NewTextHandler(&buf, nil)), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/"+marker+"/result", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	logText := buf.String()
	if strings.Contains(logText, marker) {
		t.Fatalf("raw path leaked into http log: %s", logText)
	}
	if !strings.Contains(logText, `route=http`) {
		t.Fatalf("unmatched request must log the fixed operation name: %s", logText)
	}
}

func TestLogging_UsesMatchedPattern(t *testing.T) {
	var buf bytes.Buffer
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me/visits/{planning_id}/result", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := Logging(slog.New(slog.NewTextHandler(&buf, nil)), mux)
	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/leak-path-marker-9f3a/result", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	logText := buf.String()
	if strings.Contains(logText, "leak-path-marker-9f3a") {
		t.Fatalf("path value leaked into http log: %s", logText)
	}
	if !strings.Contains(logText, "GET /api/me/visits/{planning_id}/result") {
		t.Fatalf("matched pattern missing: %s", logText)
	}
}

func TestLogging_UnknownMethodIsFixed(t *testing.T) {
	const marker = "LEAK-METHOD-9f3a"
	var buf bytes.Buffer
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := Logging(slog.New(slog.NewTextHandler(&buf, nil)), mux)
	r := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	r.Method = marker
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	logText := buf.String()
	if strings.Contains(logText, marker) {
		t.Fatalf("raw method leaked: %s", logText)
	}
	if !strings.Contains(logText, "method=METHOD") {
		t.Fatalf("expected fixed method label: %s", logText)
	}
}
