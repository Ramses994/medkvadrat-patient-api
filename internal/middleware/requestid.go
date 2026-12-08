package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
)

type ctxKey string

const RequestIDKey ctxKey = "request_id"

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := safeRequestID(r.Header.Get("X-Request-ID"))
		w.Header().Set("X-Request-ID", rid)
		ctx := context.WithValue(r.Context(), RequestIDKey, rid)
		ServeWithContext(w, r, ctx, next)
	})
}

// safeRequestID accepts only a short opaque token from the client.
// Anything else is replaced with a server-generated id so headers and logs
// never echo arbitrary client text (including on handler errors).
func safeRequestID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) < 8 || len(raw) > 64 {
		return newRequestID()
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			continue
		default:
			return newRequestID()
		}
	}
	return raw
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func GetRequestID(ctx context.Context) string {
	if v := ctx.Value(RequestIDKey); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
