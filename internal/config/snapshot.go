package config

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Snapshot is an immutable, compiled view of the configuration where all name references
// have been resolved to direct pointers for zero-allocation hot-path lookups.
type Snapshot struct {
	Raw       *Config
	Upstreams map[string]*CompiledUpstream
	Policies  map[string]*CompiledPolicy
	Routes    []*CompiledRoute
}

// CompiledUpstream holds pre-resolved configuration for an upstream pool.
type CompiledUpstream struct {
	Name      string
	Scheme    string
	Balancer  string
	Backends  []string
	Transport TransportConfig
	Health    HealthConfig
	Breaker   BreakerConfig
	Adaptive  AdaptiveConfig
}

// CompiledPolicy holds pre-calculated GCRA parameters and extractor rules.
type CompiledPolicy struct {
	Name           string
	Algorithm      string
	Rate           int64
	Period         time.Duration
	Burst          int64
	Key            KeySpec
	OnStoreFailure string
	// Precomputed GCRA emission intervals (nanoseconds)
	TNs   int64
	TauNs int64
}

// CompiledRoute maps a matched URL prefix to its target upstream and optional rate-limiting policy.
type CompiledRoute struct {
	PathPrefix string
	Upstream   *CompiledUpstream
	Policy     *CompiledPolicy
}

// Compile validates and compiles cfg into an immutable Snapshot.
func Compile(cfg *Config) (*Snapshot, error) {
	if err := Validate(cfg); err != nil {
		return nil, fmt.Errorf("compile config: %w", err)
	}

	snap := &Snapshot{
		Raw:       cfg,
		Upstreams: make(map[string]*CompiledUpstream, len(cfg.Upstreams)),
		Policies:  make(map[string]*CompiledPolicy, len(cfg.RateLimit.Policies)),
		Routes:    make([]*CompiledRoute, 0, len(cfg.Routes)),
	}

	for i := range cfg.Upstreams {
		u := &cfg.Upstreams[i]
		snap.Upstreams[u.Name] = &CompiledUpstream{
			Name:      u.Name,
			Scheme:    u.Scheme,
			Balancer:  u.Balancer,
			Backends:  append([]string(nil), u.Backends...),
			Transport: u.Transport,
			Health:    u.Health,
			Breaker:   u.Breaker,
			Adaptive:  u.Adaptive,
		}
	}

	divisor := cfg.RateLimit.Fallback.LimitDivisor
	if divisor < 1 {
		divisor = 1
	}

	for i := range cfg.RateLimit.Policies {
		p := &cfg.RateLimit.Policies[i]
		tNs := (p.Period.Nanoseconds() * int64(divisor)) / p.Rate
		tauNs := tNs * p.Burst

		snap.Policies[p.Name] = &CompiledPolicy{
			Name:           p.Name,
			Algorithm:      p.Algorithm,
			Rate:           p.Rate,
			Period:         p.Period,
			Burst:          p.Burst,
			Key:            p.Key,
			OnStoreFailure: p.OnStoreFailure,
			TNs:            tNs,
			TauNs:          tauNs,
		}
	}

	for _, r := range cfg.Routes {
		compiled := &CompiledRoute{
			PathPrefix: r.Match.PathPrefix,
			Upstream:   snap.Upstreams[r.Upstream],
		}
		if r.RateLimit != "" {
			compiled.Policy = snap.Policies[r.RateLimit]
		}
		snap.Routes = append(snap.Routes, compiled)
	}

	// Sort routes by prefix length descending (longest prefix match)
	sort.SliceStable(snap.Routes, func(i, j int) bool {
		return len(snap.Routes[i].PathPrefix) > len(snap.Routes[j].PathPrefix)
	})

	return snap, nil
}

// Match returns the longest matching CompiledRoute for the given HTTP request, or nil if no match.
func (s *Snapshot) Match(r *http.Request) *CompiledRoute {
	if r == nil || r.URL == nil {
		return nil
	}
	return s.MatchPath(r.URL.Path)
}

// MatchPath returns the longest matching CompiledRoute for the given URL path.
func (s *Snapshot) MatchPath(path string) *CompiledRoute {
	for _, route := range s.Routes {
		if strings.HasPrefix(path, route.PathPrefix) {
			return route
		}
	}
	return nil
}
