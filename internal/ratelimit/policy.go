package ratelimit

import "time"

// FailureMode defines how the limiter behaves when Redis is unavailable or slow.
type FailureMode uint8

const (
	LocalFallback FailureMode = iota
	FailOpen
	FailClosed
)

// String returns the normalized config/metric name for FailureMode.
func (m FailureMode) String() string {
	switch m {
	case LocalFallback:
		return "local_fallback"
	case FailOpen:
		return "fail_open"
	case FailClosed:
		return "fail_closed"
	default:
		return "unknown"
	}
}

// KeySpec configures how subject keys are extracted from requests.
type KeySpec struct {
	By         string // "ip" | "header" | "route"
	HeaderName string
	IPv4Prefix int // default 32
	IPv6Prefix int // default 64
}

// Policy holds compiled rate-limit parameters for a route.
type Policy struct {
	Name           string
	Algorithm      Algorithm
	Rate           int64
	Period         time.Duration
	Burst          int64
	KeyBy          KeySpec
	OnStoreFailure FailureMode
	RedisTimeout   time.Duration
}

// ToGCRA converts the policy into GCRA emission interval (T) and burst tolerance (tau)
// in nanoseconds, applying limit_divisor for local fallback enforcement.
func (p *Policy) ToGCRA(divisor int) (T, tau int64) {
	if divisor < 1 {
		divisor = 1
	}
	if p.Rate <= 0 {
		return 0, 0
	}
	T = (p.Period.Nanoseconds() * int64(divisor)) / p.Rate
	tau = T * p.Burst
	return T, tau
}
