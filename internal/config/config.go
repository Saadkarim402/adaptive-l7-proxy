package config

import (
	"time"
)

// Config represents the top-level proxy configuration.
type Config struct {
	Listen    ListenConfig     `yaml:"listen"`
	TLS       TLSConfig        `yaml:"tls"`
	Timeouts  TimeoutsConfig   `yaml:"timeouts"`
	Upstreams []UpstreamConfig `yaml:"upstreams"`
	Routes    []RouteConfig    `yaml:"routes"`
	RateLimit RateLimitConfig  `yaml:"rate_limit"`
	Telemetry TelemetryConfig  `yaml:"telemetry"`
}

// ListenConfig defines port bindings for data and admin planes.
type ListenConfig struct {
	HTTPS string `yaml:"https"`
	HTTP  string `yaml:"http"`
	Admin string `yaml:"admin"`
}

// TLSConfig defines server certificate paths and TLS protocol minimums.
type TLSConfig struct {
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
	MinVersion string `yaml:"min_version"`
}

// TimeoutsConfig defines client-facing and server-wide timeouts.
type TimeoutsConfig struct {
	ReadHeader time.Duration `yaml:"read_header"`
	Read       time.Duration `yaml:"read"`
	Write      time.Duration `yaml:"write"`
	Idle       time.Duration `yaml:"idle"`
	PreStop    time.Duration `yaml:"pre_stop"`
	Drain      time.Duration `yaml:"drain"`
}

// UpstreamConfig defines a backend cluster pool.
type UpstreamConfig struct {
	Name      string          `yaml:"name"`
	Scheme    string          `yaml:"scheme"`
	Balancer  string          `yaml:"balancer"`
	Backends  []string        `yaml:"backends"`
	Transport TransportConfig `yaml:"transport"`
	Health    HealthConfig    `yaml:"health"`
	Breaker   BreakerConfig   `yaml:"breaker"`
	Adaptive  AdaptiveConfig  `yaml:"adaptive"`
}

// TransportConfig defines upstream connection pool and deadline settings.
type TransportConfig struct {
	DialTimeout           time.Duration `yaml:"dial_timeout"`
	TLSHandshakeTimeout   time.Duration `yaml:"tls_handshake_timeout"`
	ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"`
	RequestTimeout        time.Duration `yaml:"request_timeout"`
	IdleConnTimeout       time.Duration `yaml:"idle_conn_timeout"`
	MaxIdleConnsPerHost   int           `yaml:"max_idle_conns_per_host"`
}

// HealthConfig defines active health checker parameters.
type HealthConfig struct {
	Path               string        `yaml:"path"`
	Interval           time.Duration `yaml:"interval"`
	Timeout            time.Duration `yaml:"timeout"`
	UnhealthyThreshold int           `yaml:"unhealthy_threshold"`
	HealthyThreshold   int           `yaml:"healthy_threshold"`
}

// BreakerConfig defines circuit breaker thresholds.
type BreakerConfig struct {
	MinRequests    int           `yaml:"min_requests"`
	FailureRatio   float64       `yaml:"failure_ratio"`
	ConsecFailures int           `yaml:"consec_failures"`
	Window         time.Duration `yaml:"window"`
	OpenFor        time.Duration `yaml:"open_for"`
	MaxOpenFor     time.Duration `yaml:"max_open_for"`
	JitterPct      float64       `yaml:"jitter_pct"`
	HalfOpenProbes int           `yaml:"half_open_probes"`
	CloseAfter     int           `yaml:"close_after"`
}

// AdaptiveConfig defines concurrency controller limits and parameters.
type AdaptiveConfig struct {
	Algorithm     string        `yaml:"algorithm"`
	Initial       int           `yaml:"initial"`
	Min           int           `yaml:"min"`
	Max           int           `yaml:"max"`
	Window        time.Duration `yaml:"window"`
	MinSamples    int           `yaml:"min_samples"`
	Backoff       float64       `yaml:"backoff"`
	FloorWindows  int           `yaml:"floor_windows"`
	MinRTTHorizon time.Duration `yaml:"min_rtt_horizon"`
}

// RouteConfig maps an incoming request path to an upstream pool and policy.
type RouteConfig struct {
	Match     RouteMatch `yaml:"match"`
	Upstream  string     `yaml:"upstream"`
	RateLimit string     `yaml:"rate_limit"`
}

// RouteMatch specifies URL matching criteria.
type RouteMatch struct {
	PathPrefix string `yaml:"path_prefix"`
}

// RateLimitConfig configures the central Redis store, local table, and policies.
type RateLimitConfig struct {
	Redis    RedisConfig    `yaml:"redis"`
	Fallback FallbackConfig `yaml:"fallback"`
	Policies []PolicyConfig `yaml:"policies"`
}

// RedisConfig defines Redis connection pool, timeout, and breaker settings.
type RedisConfig struct {
	Addr     string        `yaml:"addr"`
	Timeout  time.Duration `yaml:"timeout"`
	PoolSize int           `yaml:"pool_size"`
	Bulkhead int           `yaml:"bulkhead"`
	Breaker  BreakerConfig `yaml:"breaker"`
}

// FallbackConfig defines the in-memory fallback table parameters.
type FallbackConfig struct {
	Shards        int `yaml:"shards"`
	SlotsPerShard int `yaml:"slots_per_shard"`
	LimitDivisor  int `yaml:"limit_divisor"`
}

// PolicyConfig defines rate-limiting thresholds and key extractor rules.
type PolicyConfig struct {
	Name           string        `yaml:"name"`
	Algorithm      string        `yaml:"algorithm"`
	Rate           int64         `yaml:"rate"`
	Period         time.Duration `yaml:"period"`
	Burst          int64         `yaml:"burst"`
	Key            KeySpec       `yaml:"key"`
	OnStoreFailure string        `yaml:"on_store_failure"`
}

// KeySpec specifies how to extract the rate-limiting subject.
type KeySpec struct {
	By         string `yaml:"by"`
	Name       string `yaml:"name"`
	IPv4Prefix int    `yaml:"ipv4_prefix"`
	IPv6Prefix int    `yaml:"ipv6_prefix"`
}

// TelemetryConfig configures metrics, tracing, and logging.
type TelemetryConfig struct {
	OTLPEndpoint    string  `yaml:"otlp_endpoint"`
	SampleRatio     float64 `yaml:"sample_ratio"`
	LogLevel        string  `yaml:"log_level"`
	AccessLogSample float64 `yaml:"access_log_sample"`
}
