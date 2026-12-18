package middleware

import (
	"crypto/tls"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"
)

// statusRecorder wraps http.ResponseWriter to capture status code and bytes written.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	n, err := sr.ResponseWriter.Write(p)
	sr.bytes += int64(n)
	return n, err
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController / Flusher.
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// AccessLog emits structured JSON access logs via slog, sampling 2xx/3xx responses at
// sampleRatio (default 0.01 = 1%) while always logging 4xx/5xx errors (100%).
func AccessLog(log *slog.Logger, sampleRatio float64) func(http.Handler) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

			next.ServeHTTP(rec, r)

			// Errors (4xx/5xx) are logged 100%; successes are sampled at sampleRatio.
			if rec.status < 400 && rand.Float64() >= sampleRatio {
				return
			}

			durMS := float64(time.Since(start).Microseconds()) / 1000.0
			log.Info("access",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", rec.status),
				slog.Int64("bytes", rec.bytes),
				slog.Float64("dur_ms", durMS),
				slog.String("proto", normalizeProto(r.ProtoMajor)),
				slog.String("tls_version", formatTLSVersion(r.TLS)),
			)
		})
	}
}

func normalizeProto(major int) string {
	if major == 2 {
		return "h2"
	}
	return "h1"
}

func formatTLSVersion(cs *tls.ConnectionState) string {
	if cs == nil {
		return "none"
	}
	switch cs.Version {
	case tls.VersionTLS13:
		return "TLS1.3"
	case tls.VersionTLS12:
		return "TLS1.2"
	default:
		return "unknown"
	}
}
