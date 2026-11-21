package config

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseExampleConfig(t *testing.T) {
	cfg, err := ParseFile("../../configs/proxy.example.yaml")
	if err != nil {
		t.Fatalf("failed to parse example config: %v", err)
	}

	snap, err := Compile(cfg)
	if err != nil {
		t.Fatalf("failed to compile snapshot: %v", err)
	}

	if len(snap.Upstreams) != 1 {
		t.Fatalf("expected 1 upstream, got %d", len(snap.Upstreams))
	}
	apiUpstream, ok := snap.Upstreams["api"]
	if !ok {
		t.Fatal("expected 'api' upstream in snapshot")
	}
	if len(apiUpstream.Backends) != 3 {
		t.Fatalf("expected 3 backends, got %d", len(apiUpstream.Backends))
	}

	req := &http.Request{URL: &url.URL{Path: "/api/users"}}
	matched := snap.Match(req)
	if matched == nil {
		t.Fatal("expected match for /api/users")
	}
	if matched.Upstream.Name != "api" {
		t.Fatalf("expected upstream 'api', got %q", matched.Upstream.Name)
	}
	if matched.Policy == nil || matched.Policy.Name != "per_ip" {
		t.Fatal("expected policy 'per_ip' on matched route")
	}
}

func TestValidation_TableDriven(t *testing.T) {
	validYAML := `
listen:
  http: ":8080"
upstreams:
  - name: srv
    scheme: http
    balancer: least_conn
    backends: ["http://127.0.0.1:9001"]
    transport:
      idle_conn_timeout: 30s
    adaptive:
      algorithm: vegas_aimd
      min: 2
      initial: 10
      max: 100
routes:
  - match:
      path_prefix: "/api"
    upstream: srv
    rate_limit: gcra_test
rate_limit:
  fallback:
    limit_divisor: 2
  policies:
    - name: gcra_test
      algorithm: gcra
      rate: 100
      period: 1s
      burst: 50
      key:
        by: ip
`

	tests := []struct {
		name        string
		modifyYAML  func(string) string
		expectErr   bool
		errContains string
	}{
		{
			name:       "valid base configuration",
			modifyYAML: func(s string) string { return s },
			expectErr:  false,
		},
		{
			name: "unknown field rejected strictly",
			modifyYAML: func(s string) string {
				return s + "\nunknown_field: true\n"
			},
			expectErr:   true,
			errContains: "unknown_field",
		},
		{
			name: "scheme h2c rejected with clear message",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "scheme: http", "scheme: h2c", 1)
			},
			expectErr:   true,
			errContains: "scheme 'h2c' is not supported in v1; use 'http' or 'https'",
		},
		{
			name: "unsupported scheme",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "scheme: http", "scheme: grpc", 1)
			},
			expectErr:   true,
			errContains: "scheme \"grpc\" is not supported",
		},
		{
			name: "algorithm sliding_window rejected with clear message",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "algorithm: gcra", "algorithm: sliding_window", 1)
			},
			expectErr:   true,
			errContains: "algorithm 'sliding_window' is not supported in v1; only 'gcra' is implemented",
		},
		{
			name: "algorithm token_bucket rejected with clear message",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "algorithm: gcra", "algorithm: token_bucket", 1)
			},
			expectErr:   true,
			errContains: "algorithm 'token_bucket' is not supported in v1; only 'gcra' is implemented",
		},
		{
			name: "idle_conn_timeout ordering bug (must be < 60s)",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "idle_conn_timeout: 30s", "idle_conn_timeout: 60s", 1)
			},
			expectErr:   true,
			errContains: "idle_conn_timeout (1m0s) must be less than backend keep-alive timeout (60s)",
		},
		{
			name: "limit_divisor < 1 rejected",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "limit_divisor: 2", "limit_divisor: -1", 1)
			},
			expectErr:   true,
			errContains: "limit_divisor must be >= 1",
		},
		{
			name: "more than 64 backends rejected",
			modifyYAML: func(s string) string {
				var backends []string
				for i := 0; i < 65; i++ {
					backends = append(backends, `"http://backend:9000"`)
				}
				return strings.Replace(s, `backends: ["http://127.0.0.1:9001"]`, `backends: [`+strings.Join(backends, ",")+`]`, 1)
			},
			expectErr:   true,
			errContains: "max 64 backends",
		},
		{
			name: "route referencing non-existent upstream",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "upstream: srv", "upstream: nonexistent", 1)
			},
			expectErr:   true,
			errContains: "upstream \"nonexistent\" not found",
		},
		{
			name: "route referencing non-existent policy",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "rate_limit: gcra_test", "rate_limit: nonexistent_policy", 1)
			},
			expectErr:   true,
			errContains: "rate_limit policy \"nonexistent_policy\" not found",
		},
		{
			name: "rate limit burst overflow (> 2^62)",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "burst: 50", "burst: 9000000000000000000", 1)
			},
			expectErr:   true,
			errContains: "exceeds maximum 2^62 nanoseconds",
		},
		{
			name: "header key spec without header name",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "by: ip", "by: header", 1)
			},
			expectErr:   true,
			errContains: "header name cannot be empty",
		},
		{
			name: "invalid adaptive algorithm",
			modifyYAML: func(s string) string {
				return strings.Replace(s, "algorithm: vegas_aimd", "algorithm: custom_controller", 1)
			},
			expectErr:   true,
			errContains: "adaptive algorithm \"custom_controller\" must be",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := tc.modifyYAML(validYAML)
			cfg, err := ParseBytes([]byte(input))
			if tc.expectErr {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.errContains)
				}
				if !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("expected error containing %q, got %q", tc.errContains, err.Error())
				}
				var valErr *ValidationError
				if !errors.As(err, &valErr) && !strings.Contains(err.Error(), "decode config") {
					t.Fatalf("expected error to be ValidationError, got %T: %v", err, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if _, err := Compile(cfg); err != nil {
					t.Fatalf("compile failed: %v", err)
				}
			}
		})
	}
}

func TestSnapshotLongestPrefixMatching(t *testing.T) {
	cfg := &Config{
		Listen: ListenConfig{HTTP: ":8080"},
		Upstreams: []UpstreamConfig{
			{Name: "short", Scheme: "http", Balancer: "round_robin", Backends: []string{"http://1"}},
			{Name: "long", Scheme: "http", Balancer: "round_robin", Backends: []string{"http://2"}},
		},
		Routes: []RouteConfig{
			{Match: RouteMatch{PathPrefix: "/api/"}, Upstream: "short"},
			{Match: RouteMatch{PathPrefix: "/api/v2/"}, Upstream: "long"},
		},
	}

	snap, err := Compile(cfg)
	if err != nil {
		t.Fatalf("unexpected compile error: %v", err)
	}

	match1 := snap.MatchPath("/api/v2/items")
	if match1 == nil || match1.Upstream.Name != "long" {
		t.Fatalf("expected longest prefix match 'long', got %v", match1)
	}

	match2 := snap.MatchPath("/api/v1/items")
	if match2 == nil || match2.Upstream.Name != "short" {
		t.Fatalf("expected fallback prefix match 'short', got %v", match2)
	}

	match3 := snap.MatchPath("/other")
	if match3 != nil {
		t.Fatalf("expected no match, got %v", match3)
	}
}

func TestCompileGCRAMath(t *testing.T) {
	cfg := &Config{
		Listen: ListenConfig{HTTP: ":8080"},
		Upstreams: []UpstreamConfig{
			{Name: "u", Scheme: "http", Balancer: "round_robin", Backends: []string{"http://1"}},
		},
		Routes: []RouteConfig{
			{Match: RouteMatch{PathPrefix: "/"}, Upstream: "u", RateLimit: "pol"},
		},
		RateLimit: RateLimitConfig{
			Fallback: FallbackConfig{LimitDivisor: 2},
			Policies: []PolicyConfig{
				{
					Name:      "pol",
					Algorithm: "gcra",
					Rate:      10,
					Period:    1 * time.Second, // 1_000_000_000 ns
					Burst:     3,
					Key:       KeySpec{By: "ip"},
				},
			},
		},
	}

	snap, err := Compile(cfg)
	if err != nil {
		t.Fatalf("compile error: %v", err)
	}

	pol := snap.Policies["pol"]
	// T = Period * divisor / Rate = 1_000_000_000 * 2 / 10 = 200_000_000 ns (200ms)
	expectedT := int64(200_000_000)
	if pol.TNs != expectedT {
		t.Fatalf("expected T = %d ns, got %d ns", expectedT, pol.TNs)
	}

	// tau = T * Burst = 200_000_000 * 3 = 600_000_000 ns (600ms)
	expectedTau := int64(600_000_000)
	if pol.TauNs != expectedTau {
		t.Fatalf("expected Tau = %d ns, got %d ns", expectedTau, pol.TauNs)
	}
}
