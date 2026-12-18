package ratelimit

import (
	"context"
	"time"
)

// Source represents where a rate-limiting decision was made.
type Source uint8

const (
	SourceRedis Source = iota
	SourceLocal
	SourceFailOpen
	SourceFailClosed
)

// String returns a human-readable source label for metrics and logs.
func (s Source) String() string {
	switch s {
	case SourceRedis:
		return "redis"
	case SourceLocal:
		return "local"
	case SourceFailOpen:
		return "fail_open"
	case SourceFailClosed:
		return "fail_closed"
	default:
		return "unknown"
	}
}

// Reason explains why a fallback path was triggered.
type Reason uint8

const (
	ReasonTimeout Reason = iota
	ReasonError
	ReasonBreakerOpen
	ReasonBulkheadFull
)

// String returns the normalized metric label for Reason.
func (r Reason) String() string {
	switch r {
	case ReasonTimeout:
		return "timeout"
	case ReasonError:
		return "error"
	case ReasonBreakerOpen:
		return "breaker_open"
	case ReasonBulkheadFull:
		return "bulkhead_full"
	default:
		return "unknown"
	}
}

// Decision captures the outcome of an Allow evaluation.
type Decision struct {
	Allowed    bool
	Limit      int64
	Remaining  int64
	RetryAfter time.Duration
	ResetAfter time.Duration
	Source     Source
}

// Request holds rate-limit evaluation parameters.
type Request struct {
	Policy *Policy
	Key    string
	Cost   int64
}

// Limiter is the Strategy interface that stage S5 depends on.
type Limiter interface {
	Allow(ctx context.Context, r Request) (Decision, error)
}

// Observer receives rate-limiter telemetry without coupling core logic to Prometheus.
type Observer interface {
	RedisDuration(d time.Duration, outcome string)
	Fallback(policy string, why Reason, mode FailureMode)
	Decision(policy string, allowed bool, src Source)
}

// NopObserver discards all rate-limiter telemetry events.
type NopObserver struct{}

// RedisDuration implements Observer as a no-op.
func (NopObserver) RedisDuration(_ time.Duration, _ string) {}

// Fallback implements Observer as a no-op.
func (NopObserver) Fallback(_ string, _ Reason, _ FailureMode) {}

// Decision implements Observer as a no-op.
func (NopObserver) Decision(_ string, _ bool, _ Source) {}
