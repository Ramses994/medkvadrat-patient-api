package middleware

import (
	"context"
	"net/http"
)

// ServeWithContext calls next with a context-derived request and copies the
// matched ServeMux Pattern back onto the caller's request so outer Logging
// still sees the registered route template after WithContext.
// The copy runs in a defer so a panic inside next still leaves the pattern
// visible to Recover/Logging farther up the stack.
func ServeWithContext(w http.ResponseWriter, r *http.Request, ctx context.Context, next http.Handler) {
	inner := r.WithContext(ctx)
	defer func() {
		if inner.Pattern != "" {
			r.Pattern = inner.Pattern
		}
	}()
	next.ServeHTTP(w, inner)
}
