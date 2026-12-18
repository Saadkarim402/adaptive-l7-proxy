package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/adaptive"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/balancer"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/middleware"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/proxy"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit/local"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit/redisstore"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/telemetry"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/upstream"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/upstream/health"
)

// Runtime bundles the wired S1->S7 proxy pipeline, telemetry, and background loops.
type Runtime struct {
	Cfg         *atomic.Pointer[config.Snapshot]
	Metrics     *telemetry.Metrics
	Handler     http.Handler
	Pools       map[string]*upstream.Pool
	Adaptive    map[string]*adaptive.Limiter
	Policies    map[string]*ratelimit.Policy
	RateLimiter ratelimit.Limiter
	RedisCloser io.Closer

	checkers []*health.Checker
	clk      clock.Clock
	proxyH   *proxy.Handler
}

// BuildRuntime constructs and wires the complete S1->S7 proxy pipeline.
func BuildRuntime(cfg config.Config, clk clock.Clock, logOut io.Writer) (*Runtime, error) {
	if clk == nil {
		clk = clock.NewReal()
	}
	if logOut == nil {
		logOut = io.Discard
	}
	snap, err := config.Compile(&cfg)
	if err != nil {
		return nil, fmt.Errorf("compile config: %w", err)
	}
	snapPtr := &atomic.Pointer[config.Snapshot]{}
	snapPtr.Store(snap)

	metrics := telemetry.NewMetrics()
	proxyH, err := proxy.NewHandler(snapPtr)
	if err != nil {
		return nil, fmt.Errorf("proxy handler: %w", err)
	}

	rl, policies, redisCloser := buildRateLimiter(cfg.RateLimit, clk, metrics)
	pools, checkers, adaptives, err := buildUpstreams(cfg.Upstreams, clk, metrics)
	if err != nil {
		if redisCloser != nil {
			_ = redisCloser.Close() // why: best-effort cleanup on init failure
		}
		return nil, err
	}

	rt := &Runtime{
		Cfg:         snapPtr,
		Metrics:     metrics,
		Pools:       pools,
		Adaptive:    adaptives,
		Policies:    policies,
		RateLimiter: rl,
		RedisCloser: redisCloser,
		checkers:    checkers,
		clk:         clk,
		proxyH:      proxyH,
	}

	logger := slog.New(slog.NewJSONHandler(logOut, nil))
	core := http.HandlerFunc(rt.servePipeline)
	logged := middleware.AccessLog(logger, cfg.Telemetry.AccessLogSample)(core)
	withID := middleware.RequestID(logged)
	rt.Handler = middleware.Recover(logger)(withID)
	return rt, nil
}

// StartLoops launches background active health checkers and adaptive concurrency controllers.
func (rt *Runtime) StartLoops(ctx context.Context) {
	for _, c := range rt.checkers {
		c.Start(ctx)
	}
	for _, lim := range rt.Adaptive {
		go lim.Run(ctx)
	}
}

// Reload parses, validates, and atomically swaps in a new configuration Snapshot.
func (rt *Runtime) Reload(raw []byte) error {
	cfg, err := config.Parse(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("reload parse/validate: %w", err)
	}
	snap, err := config.Compile(cfg)
	if err != nil {
		return fmt.Errorf("reload compile: %w", err)
	}
	rt.Cfg.Store(snap)
	return nil
}

func (rt *Runtime) servePipeline(w http.ResponseWriter, r *http.Request) {
	startNs := rt.clk.NowNano()
	rt.Metrics.HTTPInflight.Inc()
	defer rt.Metrics.HTTPInflight.Dec()

	rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
	routeName, upName := "none", "none"
	defer func() {
		dur := time.Duration(rt.clk.NowNano() - startNs).Seconds()
		cc := codeClass(rec.status)
		rt.Metrics.HTTPRequestsTotal.WithLabelValues(routeName, r.Method, cc, upName).Inc()
		rt.Metrics.HTTPRequestDuration.WithLabelValues(routeName, cc).Observe(dur)
	}()

	snap := rt.Cfg.Load()
	if snap == nil {
		http.Error(rec, "proxy not configured", http.StatusServiceUnavailable)
		return
	}
	route := snap.Match(r)
	if route == nil {
		http.NotFound(rec, r)
		return
	}
	routeName = route.PathPrefix

	if r.Body != nil {
		r.Body = http.MaxBytesReader(rec, r.Body, proxy.DefaultMaxBodyBytes)
	}

	if lim := rt.Adaptive[route.Upstream.Name]; lim != nil {
		if !lim.TryAcquire() {
			rt.Metrics.AdaptiveShed.WithLabelValues(route.Upstream.Name, "no_capacity").Inc()
			rec.Header().Set("X-Proxy-Reason", "adaptive_limit")
			http.Error(rec, "service overloaded", http.StatusServiceUnavailable)
			return
		}
		defer lim.Release()
	}

	if route.Policy != nil {
		if pol := rt.Policies[route.Policy.Name]; pol != nil {
			key := ratelimit.ExtractKey(pol.KeyBy, ratelimit.KeyInput{
				RemoteAddr:  r.RemoteAddr,
				HeaderValue: r.Header.Get(pol.KeyBy.HeaderName),
				XFF:         r.Header.Get("X-Forwarded-For"),
				Route:       route.PathPrefix,
			}, nil)
			d, _ := rt.RateLimiter.Allow(r.Context(), ratelimit.Request{Policy: pol, Key: key, Cost: 1})
			if !d.Allowed {
				setRateLimitHeaders(rec, d)
				rec.Header().Set("X-Proxy-Reason", "rate_limited")
				http.Error(rec, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
		}
	}

	pool := rt.Pools[route.Upstream.Name]
	if pool == nil {
		http.Error(rec, "upstream not found", http.StatusBadGateway)
		return
	}
	be, ok := pool.Admit(pool.Eligible())
	if !ok {
		rec.Header().Set("X-Proxy-Reason", "no_healthy_backend")
		http.Error(rec, "no healthy backend", http.StatusServiceUnavailable)
		return
	}
	upName = route.Upstream.Name

	fwdStart := rt.clk.NowNano()
	var once sync.Once
	release := func() {
		once.Do(func() {
			rtt := time.Duration(rt.clk.NowNano() - fwdStart)
			rt.Metrics.UpstreamDuration.WithLabelValues(upName).Observe(rtt.Seconds())
			if lim := rt.Adaptive[upName]; lim != nil {
				lim.Observe(rtt, adaptiveOutcome(rec.status))
			}
			if be.Breaker != nil {
				be.Breaker.Record(rec.status < 500)
			}
			be.Release()
		})
	}
	rt.proxyH.Forward(rec, r, be.ID, route.Upstream.Transport.RequestTimeout, release)
}

func buildRateLimiter(cfg config.RateLimitConfig, clk clock.Clock, m *telemetry.Metrics) (ratelimit.Limiter, map[string]*ratelimit.Policy, io.Closer) {
	reg := ratelimit.NewRegistry()
	reg.Register(ratelimit.GCRA{})

	policies := make(map[string]*ratelimit.Policy, len(cfg.Policies))
	for _, pc := range cfg.Policies {
		alg, _ := reg.Get(pc.Algorithm)
		if alg == nil {
			alg = ratelimit.GCRA{}
		}
		policies[pc.Name] = &ratelimit.Policy{
			Name:           pc.Name,
			Rate:           pc.Rate,
			Period:         pc.Period,
			Burst:          pc.Burst,
			Algorithm:      alg,
			OnStoreFailure: parseFailureMode(pc.OnStoreFailure),
			RedisTimeout:   cfg.Redis.Timeout,
			KeyBy: ratelimit.KeySpec{
				By:         pc.Key.By,
				HeaderName: pc.Key.Name,
				IPv4Prefix: pc.Key.IPv4Prefix,
				IPv6Prefix: pc.Key.IPv6Prefix,
			},
		}
	}

	tbl := local.NewTable(cfg.Fallback.SlotsPerShard)
	fallback := local.NewLimiter(tbl, clk, cfg.Fallback.LimitDivisor)
	if cfg.Redis.Addr == "" {
		return fallback, policies, nil
	}

	client := redisstore.NewClient(redisstore.Config{
		Addr:     cfg.Redis.Addr,
		PoolSize: cfg.Redis.PoolSize,
		Timeout:  cfg.Redis.Timeout,
	})
	primary := ratelimit.NewRedisLimiter(redisstore.NewRunner(client))
	brk := breaker.New(toBreakerConfig(cfg.Redis.Breaker), clk, m.RedisBreakerObserver())
	res := ratelimit.NewResilient(ratelimit.ResilientConfig{
		Primary:     primary,
		Fallback:    fallback,
		Breaker:     brk,
		Clock:       clk,
		Observer:    m.RateLimitObserver(),
		BulkheadCap: cfg.Redis.Bulkhead,
	})
	return res, policies, client
}

func buildUpstreams(cfgs []config.UpstreamConfig, clk clock.Clock, m *telemetry.Metrics) (map[string]*upstream.Pool, []*health.Checker, map[string]*adaptive.Limiter, error) {
	pools := make(map[string]*upstream.Pool, len(cfgs))
	adaptives := make(map[string]*adaptive.Limiter, len(cfgs))
	var checkers []*health.Checker

	for _, uc := range cfgs {
		var backends []*upstream.Backend
		var targets []health.Target
		for _, rawURL := range uc.Backends {
			u, err := url.Parse(rawURL)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("upstream %q backend %q: %w", uc.Name, rawURL, err)
			}
			b := &upstream.Backend{
				ID:      rawURL,
				URL:     u,
				Breaker: breaker.New(toBreakerConfig(uc.Breaker), clk, m.BackendBreakerObserver(uc.Name, rawURL)),
			}
			b.Healthy.Store(true)
			backends = append(backends, b)
			targets = append(targets, health.Target{URL: rawURL, Healthy: &b.Healthy})
		}
		var bal balancer.Balancer = balancer.P2C{}
		if uc.Balancer == "round_robin" {
			bal = &balancer.RoundRobin{}
		}
		pool := &upstream.Pool{Name: uc.Name, Backends: backends, Balancer: bal}
		pools[uc.Name] = pool
		checkers = append(checkers, health.NewChecker(health.Config{
			Path:               uc.Health.Path,
			Interval:           uc.Health.Interval,
			Timeout:            uc.Health.Timeout,
			UnhealthyThreshold: uc.Health.UnhealthyThreshold,
			HealthyThreshold:   uc.Health.HealthyThreshold,
		}, targets))
		adaptives[uc.Name] = buildAdaptive(uc.Adaptive, clk)
	}
	return pools, checkers, adaptives, nil
}

func buildAdaptive(ac config.AdaptiveConfig, clk clock.Clock) *adaptive.Limiter {
	var algo adaptive.Algorithm = adaptive.None{Max: ac.Max}
	switch ac.Algorithm {
	case "vegas_aimd":
		algo = adaptive.NewVegasAIMD(clk, adaptive.VegasConfig{
			Min: ac.Min, Max: ac.Max, MinSamples: ac.MinSamples,
			Backoff: ac.Backoff, FloorWindows: ac.FloorWindows,
		})
	case "aimd":
		algo = &adaptive.AIMD{Min: ac.Min, Max: ac.Max, MinSamples: ac.MinSamples, Backoff: ac.Backoff}
	}
	return adaptive.NewLimiter(adaptive.Config{InitialLimit: ac.Initial, Window: ac.Window, Algorithm: algo})
}

func toBreakerConfig(bc config.BreakerConfig) breaker.Config {
	return breaker.Config{
		MinRequests: bc.MinRequests, FailureRatio: bc.FailureRatio,
		ConsecFailures: bc.ConsecFailures, Window: bc.Window,
		OpenFor: bc.OpenFor, MaxOpenFor: bc.MaxOpenFor,
		JitterPct: bc.JitterPct, HalfOpenProbes: bc.HalfOpenProbes, CloseAfter: bc.CloseAfter,
	}
}

func parseFailureMode(s string) ratelimit.FailureMode {
	switch s {
	case "fail_open":
		return ratelimit.FailOpen
	case "fail_closed":
		return ratelimit.FailClosed
	default:
		return ratelimit.LocalFallback
	}
}

func setRateLimitHeaders(w http.ResponseWriter, d ratelimit.Decision) {
	w.Header().Set("X-RateLimit-Limit", strconv.FormatInt(d.Limit, 10))
	w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(d.Remaining, 10))
	if d.RetryAfter > 0 {
		secs := int64(d.RetryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
	}
}

func adaptiveOutcome(status int) adaptive.Outcome {
	if status >= 500 {
		return adaptive.OutcomeDropped
	}
	if status >= 400 {
		return adaptive.OutcomeIgnore
	}
	return adaptive.OutcomeSuccess
}

func codeClass(status int) string {
	return strconv.Itoa(status/100) + "xx"
}

type statusCapture struct {
	http.ResponseWriter
	status int
}

func (s *statusCapture) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
