package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

func TestBuildRuntime_EndToEndAndReload(t *testing.T) {
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("pong")) // why: test backend response
	}))
	defer be.Close()

	mr := miniredis.RunT(t)
	cfg := config.Config{
		Listen: config.ListenConfig{HTTP: "127.0.0.1:0", Admin: "127.0.0.1:0"},
		Upstreams: []config.UpstreamConfig{{
			Name: "core", Scheme: "http", Balancer: "least_conn", Backends: []string{be.URL},
			Adaptive: config.AdaptiveConfig{Algorithm: "vegas_aimd", Initial: 8, Min: 2, Max: 16, Window: 50 * time.Millisecond},
		}},
		Routes: []config.RouteConfig{{
			Match: config.RouteMatch{PathPrefix: "/api/"}, Upstream: "core", RateLimit: "api",
		}},
		RateLimit: config.RateLimitConfig{
			Redis:    config.RedisConfig{Addr: mr.Addr(), Timeout: 50 * time.Millisecond, PoolSize: 4, Bulkhead: 16},
			Fallback: config.FallbackConfig{Shards: 64, SlotsPerShard: 16, LimitDivisor: 1},
			Policies: []config.PolicyConfig{{
				Name: "api", Algorithm: "gcra", Rate: 10, Period: time.Second, Burst: 2,
				Key: config.KeySpec{By: "header", Name: "X-Api-Key"}, OnStoreFailure: "local_fallback",
			}},
		},
	}

	rt, err := BuildRuntime(cfg, clock.NewFake(1_000_000_000), nil)
	if err != nil {
		t.Fatalf("BuildRuntime failed: %v", err)
	}
	defer func() {
		if rt.RedisCloser != nil {
			_ = rt.RedisCloser.Close() // why: test cleanup
		}
	}()

	// Two allowed requests (burst=2), then 429 rate_limited.
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.Header.Set("X-Api-Key", "k1")
		rec := httptest.NewRecorder()
		rt.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d expected 200, got %d (%s)", i, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Request-ID") == "" {
			t.Fatalf("expected X-Request-ID header")
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("X-Api-Key", "k1")
	rec := httptest.NewRecorder()
	rt.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("X-Proxy-Reason") != "rate_limited" {
		t.Fatalf("expected 429 rate_limited, got %d reason=%q", rec.Code, rec.Header().Get("X-Proxy-Reason"))
	}

	// Verify /metrics records proxy_http_requests_total.
	mRec := httptest.NewRecorder()
	rt.Metrics.Handler().ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(mRec.Body.String(), "proxy_http_requests_total") {
		t.Fatalf("expected proxy_http_requests_total in /metrics")
	}

	// Hot reload a new route path prefix.
	yamlCfg := fmt.Sprintf(`
listen:
  http: "127.0.0.1:0"
  admin: "127.0.0.1:0"
upstreams:
  - name: core
    scheme: http
    balancer: least_conn
    backends: [%q]
routes:
  - match:
      path_prefix: "/v2/"
    upstream: core
`, be.URL)
	if err := rt.Reload([]byte(yamlCfg)); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	v2Rec := httptest.NewRecorder()
	rt.Handler.ServeHTTP(v2Rec, httptest.NewRequest(http.MethodGet, "/v2/ok", nil))
	if v2Rec.Code != http.StatusOK {
		t.Fatalf("expected /v2/ok -> 200 after reload, got %d", v2Rec.Code)
	}
}
