package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSafeRequestID_RejectsArbitraryClientText(t *testing.T) {
	const marker = "leak-reqid-marker-9f3a http://evil.example"
	got := safeRequestID(marker)
	if got == marker || strings.Contains(got, "leak-reqid") || strings.Contains(got, "http") {
		t.Fatalf("unsafe id kept: %s", got)
	}
	if len(got) != 32 {
		t.Fatalf("expected server hex id, got %s", got)
	}
	ok := safeRequestID("abcd-1234-EFGH_90")
	if ok != "abcd-1234-EFGH_90" {
		t.Fatalf("valid id rejected: %s", ok)
	}
}

func TestRequestID_HeaderNeverEchoesUnsafeClientValue(t *testing.T) {
	const marker = "leak-reqid-marker-9f3a"
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetRequestID(r.Context())
		w.WriteHeader(http.StatusTeapot)
	}))
	r := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	r.Header.Set("X-Request-ID", marker+"/../etc/passwd")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	out := w.Header().Get("X-Request-ID")
	if out == "" || strings.Contains(out, marker) || strings.Contains(out, "passwd") {
		t.Fatalf("response header echoed client id: %q", out)
	}
	if seen != out {
		t.Fatalf("context id %q != header %q", seen, out)
	}
}
