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
	const methodMarker = "LEAK-METHOD-9f3a"
	const reqMarker = "leak-reqid-marker-9f3a"
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	mux := http.NewServeMux()
	// Method-agnostic pattern so a non-standard verb still matches and panics.
	mux.HandleFunc("/api/me/visits/{planning_id}/result", func(http.ResponseWriter, *http.Request) {
		panic(panicMarker)
	})

	var h http.Handler = mux
	h = Recover(logger, h)
	h = Logging(logger, h)
	h = RequestID(h)

	r := httptest.NewRequest(http.MethodGet, "/api/me/visits/"+pathMarker+"/result", nil)
	r.Method = methodMarker
	r.Header.Set("X-Request-ID", reqMarker+" http://evil.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d", w.Code)
	}
	outID := w.Header().Get("X-Request-ID")
	if outID == "" || strings.Contains(outID, reqMarker) || strings.Contains(outID, "http") {
		t.Fatalf("response echoed unsafe request id: %q", outID)
	}
	if len(outID) != 32 {
		t.Fatalf("expected server hex id in header, got %q", outID)
	}
	logText := buf.String()
	for _, leak := range []string{pathMarker, panicMarker, methodMarker, reqMarker, "evil.example"} {
		if strings.Contains(logText, leak) {
			t.Fatalf("leak %q in log: %s", leak, logText)
		}
	}
	if !strings.Contains(logText, "/api/me/visits/{planning_id}/result") {
		t.Fatalf("matched pattern missing after RequestID/WithContext: %s", logText)
	}
	if !strings.Contains(logText, "method=METHOD") {
		t.Fatalf("non-standard method must be fixed: %s", logText)
	}
	if !strings.Contains(logText, "class=panic") {
		t.Fatalf("recover must log fixed class: %s", logText)
	}
	if strings.Contains(logText, `route=http`) && !strings.Contains(logText, "{planning_id}") {
		t.Fatalf("fallback route=http must not win when pattern is known: %s", logText)
	}
	want := "request_id=" + outID
	if strings.Count(logText, want) < 2 {
		t.Fatalf("header id must appear in both http request and panic recovered logs: header=%s log=%s", outID, logText)
	}
}

func TestLoggingChain_RequestIDMatchesHeaderOnPanic(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})
	var h http.Handler = mux
	h = Recover(logger, h)
	h = Logging(logger, h)
	h = RequestID(h)

	r := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	r.Header.Set("X-Request-ID", "!!!invalid!!!")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	outID := w.Header().Get("X-Request-ID")
	if outID == "" || strings.Contains(outID, "invalid") {
		t.Fatalf("header=%q", outID)
	}
	logText := buf.String()
	httpLine := ""
	panicLine := ""
	for _, line := range strings.Split(logText, "\n") {
		if strings.Contains(line, `msg="http request"`) {
			httpLine = line
		}
		if strings.Contains(line, `msg="panic recovered"`) {
			panicLine = line
		}
	}
	if httpLine == "" || panicLine == "" {
		t.Fatalf("missing log lines: %s", logText)
	}
	want := "request_id=" + outID
	if !strings.Contains(httpLine, want) || !strings.Contains(panicLine, want) {
		t.Fatalf("id mismatch header=%s http=%s panic=%s", outID, httpLine, panicLine)
	}
}
