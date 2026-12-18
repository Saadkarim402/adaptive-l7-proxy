package telemetry

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

// Metrics holds all proxy_* Prometheus collectors on an isolated registry.
type Metrics struct {
	reg *prometheus.Registry

	HTTPRequestsTotal          *prometheus.CounterVec
	HTTPRequestDuration        *prometheus.HistogramVec
	UpstreamDuration           *prometheus.HistogramVec
	ProxyOverhead              *prometheus.HistogramVec
	HTTPInflight               prometheus.Gauge
	RateLimitDecisions         *prometheus.CounterVec
	RateLimitRedisDuration     *prometheus.HistogramVec
	RateLimitFallback          *prometheus.CounterVec
	RateLimitRedisBreakerState prometheus.Gauge
	RateLimitLocalEvictions    prometheus.Counter
	RateLimitLocalLiveKeys     prometheus.Gauge
	AdaptiveLimit              *prometheus.GaugeVec
	AdaptiveInflight           *prometheus.GaugeVec
	AdaptiveMinRTT             *prometheus.GaugeVec
	AdaptiveSampleRTT          *prometheus.GaugeVec
	AdaptiveShed               *prometheus.CounterVec
	BreakerState               *prometheus.GaugeVec
	BreakerTransitions         *prometheus.CounterVec
	UpstreamHealthy            *prometheus.GaugeVec
	ShutdownForced             prometheus.Counter
}

// NewMetrics constructs and registers all proxy_* metrics on a fresh Registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		reg: reg,
		HTTPRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "proxy_http_requests_total",
			Help: "Total HTTP requests handled by route, method, code class, and upstream.",
		}, []string{"route", "method", "code_class", "upstream"}),
		HTTPRequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "proxy_http_request_duration_seconds",
			Help:    "End-to-end request duration from headers received to last byte written.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}, []string{"route", "code_class"}),
		UpstreamDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "proxy_upstream_duration_seconds",
			Help:    "Upstream RoundTrip TTFB duration.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}, []string{"upstream"}),
		ProxyOverhead: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "proxy_overhead_seconds",
			Help:    "Proxy processing overhead before upstream I/O starts.",
			Buckets: []float64{0.00005, 0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025},
		}, []string{"stage"}),
		HTTPInflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "proxy_http_inflight_requests",
			Help: "Current number of inflight HTTP requests.",
		}),
		RateLimitDecisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "proxy_ratelimit_decisions_total",
			Help: "Rate limiter decisions by policy, decision, and source.",
		}, []string{"policy", "decision", "source"}),
		RateLimitRedisDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "proxy_ratelimit_redis_duration_seconds",
			Help:    "Redis rate-limit script call duration.",
			Buckets: []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05},
		}, []string{"outcome"}),
		RateLimitFallback: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "proxy_ratelimit_fallback_total",
			Help: "Rate limiter fallback activations by policy, reason, and mode.",
		}, []string{"policy", "reason", "mode"}),
		RateLimitRedisBreakerState: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "proxy_ratelimit_redis_breaker_state",
			Help: "Redis circuit breaker state (0=closed, 1=open, 2=half_open).",
		}),
		RateLimitLocalEvictions: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "proxy_ratelimit_local_evictions_total",
			Help: "Total min-TAT evictions in the sharded local rate-limit table.",
		}),
		RateLimitLocalLiveKeys: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "proxy_ratelimit_local_live_keys",
			Help: "Sampled live keys in the local rate-limit table.",
		}),
		AdaptiveLimit: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_adaptive_limit",
			Help: "Current adaptive concurrency limit per upstream/backend.",
		}, []string{"upstream", "backend"}),
		AdaptiveInflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_adaptive_inflight",
			Help: "Current adaptive inflight requests per upstream/backend.",
		}, []string{"upstream", "backend"}),
		AdaptiveMinRTT: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_adaptive_min_rtt_seconds",
			Help: "Tracked baseline minimum RTT per upstream/backend.",
		}, []string{"upstream", "backend"}),
		AdaptiveSampleRTT: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_adaptive_sample_rtt_seconds",
			Help: "Last window p50 RTT sample per upstream/backend.",
		}, []string{"upstream", "backend"}),
		AdaptiveShed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "proxy_adaptive_shed_total",
			Help: "Total requests shed by adaptive concurrency control.",
		}, []string{"upstream", "reason"}),
		BreakerState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_breaker_state",
			Help: "Backend circuit breaker state (0=closed, 1=open, 2=half_open).",
		}, []string{"upstream", "backend"}),
		BreakerTransitions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "proxy_breaker_transitions_total",
			Help: "Backend circuit breaker state transitions.",
		}, []string{"upstream", "backend", "from", "to"}),
		UpstreamHealthy: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "proxy_upstream_healthy",
			Help: "Backend health status (1=healthy, 0=unhealthy).",
		}, []string{"upstream", "backend"}),
		ShutdownForced: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "proxy_shutdown_forced_total",
			Help: "Total forced shutdowns after drain timeout.",
		}),
	}

	reg.MustRegister(
		m.HTTPRequestsTotal, m.HTTPRequestDuration, m.UpstreamDuration, m.ProxyOverhead, m.HTTPInflight,
		m.RateLimitDecisions, m.RateLimitRedisDuration, m.RateLimitFallback, m.RateLimitRedisBreakerState,
		m.RateLimitLocalEvictions, m.RateLimitLocalLiveKeys,
		m.AdaptiveLimit, m.AdaptiveInflight, m.AdaptiveMinRTT, m.AdaptiveSampleRTT, m.AdaptiveShed,
		m.BreakerState, m.BreakerTransitions, m.UpstreamHealthy, m.ShutdownForced,
	)
	return m
}

// Handler returns the Prometheus HTTP exposition handler for /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// RateLimitObserver returns a ratelimit.Observer wired to this Metrics instance.
func (m *Metrics) RateLimitObserver() ratelimit.Observer {
	return &rlObserver{m: m}
}

// BackendBreakerObserver returns a breaker.Observer for a specific upstream/backend pair.
func (m *Metrics) BackendBreakerObserver(upstream, backend string) breaker.Observer {
	return &backendBreakerObserver{
		state: m.BreakerState.WithLabelValues(upstream, backend),
		trans: m.BreakerTransitions,
		up:    upstream,
		be:    backend,
	}
}

// RedisBreakerObserver returns a breaker.Observer for the Redis circuit breaker.
func (m *Metrics) RedisBreakerObserver() breaker.Observer {
	return &redisBreakerObserver{gauge: m.RateLimitRedisBreakerState}
}

type rlObserver struct{ m *Metrics }

func (o *rlObserver) RedisDuration(d time.Duration, outcome string) {
	o.m.RateLimitRedisDuration.WithLabelValues(outcome).Observe(d.Seconds())
}

func (o *rlObserver) Fallback(policy string, why ratelimit.Reason, mode ratelimit.FailureMode) {
	o.m.RateLimitFallback.WithLabelValues(policy, why.String(), mode.String()).Inc()
}

func (o *rlObserver) Decision(policy string, allowed bool, src ratelimit.Source) {
	dec := "rejected"
	if allowed {
		dec = "allowed"
	}
	o.m.RateLimitDecisions.WithLabelValues(policy, dec, src.String()).Inc()
}

type backendBreakerObserver struct {
	state prometheus.Gauge
	trans *prometheus.CounterVec
	up    string
	be    string
}

func (o *backendBreakerObserver) Transition(from, to breaker.State) {
	o.state.Set(float64(to))
	o.trans.WithLabelValues(o.up, o.be, from.String(), to.String()).Inc()
}

type redisBreakerObserver struct {
	gauge prometheus.Gauge
}

func (o *redisBreakerObserver) Transition(_, to breaker.State) {
	o.gauge.Set(float64(to))
}
