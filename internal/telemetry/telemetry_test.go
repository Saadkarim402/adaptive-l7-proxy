package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

func TestMetricsExpositionAndObservers(t *testing.T) {
	m := NewMetrics()

	rlObs := m.RateLimitObserver()
	rlObs.RedisDuration(2*time.Millisecond, "ok")
	rlObs.Decision("api", true, ratelimit.SourceRedis)
	rlObs.Fallback("api", ratelimit.ReasonTimeout, ratelimit.LocalFallback)

	brkObs := m.BackendBreakerObserver("up-a", "be-1")
	brkObs.Transition(breaker.Closed, breaker.Open)

	redisBrkObs := m.RedisBreakerObserver()
	redisBrkObs.Transition(breaker.Closed, breaker.Open)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"proxy_ratelimit_decisions_total",
		"proxy_ratelimit_redis_duration_seconds",
		"proxy_ratelimit_fallback_total",
		"proxy_breaker_transitions_total",
		"proxy_ratelimit_redis_breaker_state 1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics output missing %q", want)
		}
	}
}

func TestInitTracer_LocalNoEndpoint(t *testing.T) {
	tp, err := InitTracer(context.Background(), TracingConfig{SampleRatio: 0.1})
	if err != nil {
		t.Fatalf("InitTracer failed: %v", err)
	}
	if err := tp.Shutdown(context.Background()); err != nil {
		t.Fatalf("TracerProvider shutdown failed: %v", err)
	}
}
