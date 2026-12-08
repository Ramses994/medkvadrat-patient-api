package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoggingChain_PreservesPatternAndHidesPathPanic(t *testing.T) {
	const pathMarker = "leak-path-marker-9f3a"
	const panicMarker = "panic-marker-7c1e"
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me/visits/{planning_id}/result", func(http.ResponseWriter, *http.Request) {
		panic(panicMarker)
	})

	var h http.Handler = mux
	h = RequestID(h)
	h = Recover(logger, h)
	h = Logging(logger, h)

	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/"+pathMarker+"/result", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d", w.Code)
	}
	logText := buf.String()
	for _, leak := range []string{pathMarker, panicMarker} {
		if strings.Contains(logText, leak) {
			t.Fatalf("leak %q in log: %s", leak, logText)
		}
	}
	if !strings.Contains(logText, "GET /api/me/visits/{planning_id}/result") {
		t.Fatalf("matched pattern missing after RequestID/WithContext: %s", logText)
	}
	if !strings.Contains(logText, "class=panic") {
		t.Fatalf("recover must log fixed class: %s", logText)
	}
	if strings.Contains(logText, `route=http`) && !strings.Contains(logText, "{planning_id}") {
		t.Fatalf("fallback route=http must not win when pattern is known: %s", logText)
	}
}
