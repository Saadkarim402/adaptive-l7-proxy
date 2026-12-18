package middleware

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
)

const requestIDHeader = "X-Request-ID"

type reqIDCtxKey struct{}

// RequestIDFromContext returns the request ID stored in ctx, or "" if absent.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(reqIDCtxKey{}).(string)
	return id
}

// IsValidRequestID reports whether id matches [A-Za-z0-9-_]{8,64}.
func IsValidRequestID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func generateRequestID() string {
	// 128-bit hex correlation ID via math/rand/v2 (ARCH §8.3).
	return fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64())
}

// RequestID validates inbound X-Request-ID (or generates a 128-bit hex ID),
// echoes it on the response, forwards it upstream, and stores it in context.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(requestIDHeader)
		if !IsValidRequestID(id) {
			id = generateRequestID()
		}
		r.Header.Set(requestIDHeader, id)
		w.Header().Set(requestIDHeader, id)
		ctx := context.WithValue(r.Context(), reqIDCtxKey{}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
