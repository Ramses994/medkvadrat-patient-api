package middleware

import (
	"log/slog"
	"net/http"
	"time"
)

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func Logging(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()

		next.ServeHTTP(sw, r)

		logger.Info(
			"http request",
			"request_id", GetRequestID(r.Context()),
			"method", httpMethodName(r.Method),
			"route", httpRouteName(r),
			"status", sw.status,
			"latency_ms", time.Since(start).Milliseconds(),
		)
	})
}

// httpMethodName keeps standard verbs; anything else is a fixed label so logs
// never echo arbitrary client method text.
func httpMethodName(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "METHOD"
	}
}

// httpRouteName is a fixed operation label: the matched ServeMux pattern when known,
// never the raw request path (which may carry identifiers or attacker-controlled text).
func httpRouteName(r *http.Request) string {
	if r != nil && r.Pattern != "" {
		return r.Pattern
	}
	return "http"
}
