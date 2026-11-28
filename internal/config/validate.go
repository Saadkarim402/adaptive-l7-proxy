package config

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrInvalidConfig is a sentinel error for validation failures.
var ErrInvalidConfig = errors.New("invalid configuration")

// ValidationError describes a constraint violation at a specific YAML path.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("invalid config at %s: %s", e.Field, e.Message)
}

func (e *ValidationError) Unwrap() error {
	return ErrInvalidConfig
}

// Validate verifies all configuration invariants and bounds.
func Validate(cfg *Config) error {
	if cfg == nil {
		return &ValidationError{Field: "config", Message: "config cannot be nil"}
	}
	if err := validateListen(&cfg.Listen); err != nil {
		return err
	}
	if err := validateTLS(&cfg.TLS); err != nil {
		return err
	}
	if err := validateTimeouts(&cfg.Timeouts); err != nil {
		return err
	}
	if err := validateUpstreams(cfg.Upstreams); err != nil {
		return err
	}
	if err := validateRateLimit(&cfg.RateLimit); err != nil {
		return err
	}
	return validateRoutes(cfg.Routes, cfg.Upstreams, cfg.RateLimit.Policies)
}

func validateListen(l *ListenConfig) error {
	if l.HTTPS == "" && l.HTTP == "" {
		return &ValidationError{Field: "listen", Message: "at least one of https or http must be configured"}
	}
	return nil
}

func validateTLS(t *TLSConfig) error {
	if t.CertFile == "" && t.KeyFile == "" {
		return nil
	}
	if t.CertFile == "" || t.KeyFile == "" {
		return &ValidationError{Field: "tls", Message: "both cert_file and key_file must be specified"}
	}
	if t.MinVersion != "" && t.MinVersion != "1.2" && t.MinVersion != "1.3" {
		return &ValidationError{Field: "tls.min_version", Message: "min_version must be '1.2' or '1.3'"}
	}
	return nil
}

func validateTimeouts(t *TimeoutsConfig) error {
	if t.PreStop <= 0 {
		t.PreStop = 5 * time.Second
	}
	if t.Drain <= 0 {
		t.Drain = 30 * time.Second
	}
	return nil
}

func validateUpstreams(upstreams []UpstreamConfig) error {
	if len(upstreams) == 0 {
		return &ValidationError{Field: "upstreams", Message: "at least one upstream must be configured"}
	}
	names := make(map[string]struct{}, len(upstreams))
	for i := range upstreams {
		u := &upstreams[i]
		path := fmt.Sprintf("upstreams[%d]", i)
		if u.Name == "" {
			return &ValidationError{Field: path + ".name", Message: "upstream name cannot be empty"}
		}
		if _, exists := names[u.Name]; exists {
			return &ValidationError{Field: path + ".name", Message: fmt.Sprintf("duplicate upstream name %q", u.Name)}
		}
		names[u.Name] = struct{}{}
		if err := validateUpstreamPool(u, path); err != nil {
			return err
		}
	}
	return nil
}

func validateUpstreamPool(u *UpstreamConfig, path string) error {
	if len(u.Backends) == 0 {
		return &ValidationError{Field: path + ".backends", Message: "upstream must have at least one backend"}
	}
	if len(u.Backends) > 64 {
		// Balancer tracks eligible backends in a uint64 bitmask (1 bit per backend).
		return &ValidationError{Field: path + ".backends", Message: "max 64 backends per upstream pool (uint64 bitmask limit)"}
	}

	switch u.Scheme {
	case "http", "https":
	case "h2c":
		return &ValidationError{Field: path + ".scheme", Message: "scheme 'h2c' is not supported in v1; use 'http' or 'https'"}
	default:
		return &ValidationError{Field: path + ".scheme", Message: fmt.Sprintf("scheme %q is not supported; must be 'http' or 'https'", u.Scheme)}
	}

	if u.Balancer != "least_conn" && u.Balancer != "round_robin" {
		return &ValidationError{Field: path + ".balancer", Message: "balancer must be 'least_conn' or 'round_robin'"}
	}

	// Ordering rule (ARCH §5): idle_conn_timeout must be < backend keep-alive (default 60s)
	if u.Transport.IdleConnTimeout >= 60*time.Second {
		return &ValidationError{
			Field:   path + ".transport.idle_conn_timeout",
			Message: fmt.Sprintf("idle_conn_timeout (%v) must be less than backend keep-alive timeout (60s)", u.Transport.IdleConnTimeout),
		}
	}

	return validateAdaptive(&u.Adaptive, path+".adaptive")
}

func validateAdaptive(a *AdaptiveConfig, path string) error {
	if a.Algorithm == "" {
		a.Algorithm = "none"
	}
	switch a.Algorithm {
	case "vegas_aimd", "aimd", "none":
	default:
		return &ValidationError{Field: path + ".algorithm", Message: fmt.Sprintf("adaptive algorithm %q must be 'vegas_aimd', 'aimd', or 'none'", a.Algorithm)}
	}

	if a.Min < 0 {
		return &ValidationError{Field: path + ".min", Message: "min must be non-negative"}
	}
	if a.Max < a.Min && a.Max > 0 {
		return &ValidationError{Field: path + ".max", Message: "max must be >= min"}
	}
	if a.Initial < a.Min && a.Initial > 0 {
		return &ValidationError{Field: path + ".initial", Message: "initial must be >= min"}
	}
	return nil
}

func validateRateLimit(rl *RateLimitConfig) error {
	if rl.Fallback.LimitDivisor < 1 {
		if rl.Fallback.LimitDivisor == 0 {
			rl.Fallback.LimitDivisor = 1
		} else {
			return &ValidationError{Field: "rate_limit.fallback.limit_divisor", Message: "limit_divisor must be >= 1"}
		}
	}

	div := rl.Fallback.LimitDivisor
	names := make(map[string]struct{}, len(rl.Policies))
	for i := range rl.Policies {
		p := &rl.Policies[i]
		path := fmt.Sprintf("rate_limit.policies[%d]", i)
		if p.Name == "" {
			return &ValidationError{Field: path + ".name", Message: "policy name cannot be empty"}
		}
		if _, exists := names[p.Name]; exists {
			return &ValidationError{Field: path + ".name", Message: fmt.Sprintf("duplicate policy name %q", p.Name)}
		}
		names[p.Name] = struct{}{}
		if err := validatePolicy(p, div, path); err != nil {
			return err
		}
	}
	return nil
}

func validatePolicy(p *PolicyConfig, divisor int, path string) error {
	switch p.Algorithm {
	case "gcra":
	case "sliding_window", "token_bucket":
		return &ValidationError{Field: path + ".algorithm", Message: fmt.Sprintf("algorithm '%s' is not supported in v1; only 'gcra' is implemented", p.Algorithm)}
	default:
		return &ValidationError{Field: path + ".algorithm", Message: fmt.Sprintf("unsupported algorithm '%s'; only 'gcra' is implemented", p.Algorithm)}
	}

	if p.Rate <= 0 {
		return &ValidationError{Field: path + ".rate", Message: "rate must be > 0"}
	}
	if p.Period <= 0 {
		return &ValidationError{Field: path + ".period", Message: "period must be > 0"}
	}
	if p.Burst <= 0 {
		return &ValidationError{Field: path + ".burst", Message: "burst must be > 0"}
	}

	// Cost <= Burst invariant: cost=1 is minimum; burst cannot be < 1
	if p.Burst < 1 {
		return &ValidationError{Field: path + ".burst", Message: "burst must be >= cost (minimum 1)"}
	}

	// Arithmetic overflow validation: T * Burst < 2^62 with limit_divisor applied
	periodNs := float64(p.Period.Nanoseconds())
	tNs := (periodNs * float64(divisor)) / float64(p.Rate)
	tauNs := tNs * float64(p.Burst)

	const maxTau = float64(int64(1) << 62)
	if tauNs >= maxTau || math.IsInf(tauNs, 0) || math.IsNaN(tauNs) {
		return &ValidationError{
			Field:   path,
			Message: "T*burst (tau) exceeds maximum 2^62 nanoseconds; reduce period or burst, or increase rate",
		}
	}

	if err := validateKeySpec(&p.Key, path+".key"); err != nil {
		return err
	}

	switch p.OnStoreFailure {
	case "local_fallback", "fail_open", "fail_closed", "":
	default:
		return &ValidationError{Field: path + ".on_store_failure", Message: "on_store_failure must be 'local_fallback', 'fail_open', or 'fail_closed'"}
	}
	return nil
}

func validateKeySpec(k *KeySpec, path string) error {
	switch k.By {
	case "ip":
		if k.IPv4Prefix != 0 && (k.IPv4Prefix < 1 || k.IPv4Prefix > 32) {
			return &ValidationError{Field: path + ".ipv4_prefix", Message: "ipv4_prefix must be between 1 and 32"}
		}
		if k.IPv6Prefix != 0 && (k.IPv6Prefix < 1 || k.IPv6Prefix > 128) {
			return &ValidationError{Field: path + ".ipv6_prefix", Message: "ipv6_prefix must be between 1 and 128"}
		}
	case "header":
		if strings.TrimSpace(k.Name) == "" {
			return &ValidationError{Field: path + ".name", Message: "header name cannot be empty when key by=header"}
		}
	case "route":
	default:
		return &ValidationError{Field: path + ".by", Message: "key by must be 'ip', 'header', or 'route'"}
	}
	return nil
}

func validateRoutes(routes []RouteConfig, upstreams []UpstreamConfig, policies []PolicyConfig) error {
	if len(routes) == 0 {
		return &ValidationError{Field: "routes", Message: "at least one route must be configured"}
	}

	upstreamSet := make(map[string]struct{}, len(upstreams))
	for _, u := range upstreams {
		upstreamSet[u.Name] = struct{}{}
	}

	policySet := make(map[string]struct{}, len(policies))
	for _, p := range policies {
		policySet[p.Name] = struct{}{}
	}

	for i, r := range routes {
		path := fmt.Sprintf("routes[%d]", i)
		if !strings.HasPrefix(r.Match.PathPrefix, "/") {
			return &ValidationError{Field: path + ".match.path_prefix", Message: "path_prefix must start with '/'"}
		}
		if _, ok := upstreamSet[r.Upstream]; !ok {
			return &ValidationError{Field: path + ".upstream", Message: fmt.Sprintf("upstream %q not found in upstreams configuration", r.Upstream)}
		}
		if r.RateLimit != "" {
			if _, ok := policySet[r.RateLimit]; !ok {
				return &ValidationError{Field: path + ".rate_limit", Message: fmt.Sprintf("rate_limit policy %q not found in rate_limit.policies", r.RateLimit)}
			}
		}
	}
	return nil
}
