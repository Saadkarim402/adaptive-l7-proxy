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
	Key  string
	Cost int64
}

// Limiter is the strategy interface for rate limit evaluation.
type Limiter interface {
	Allow(ctx context.Context, r Request) (Decision, error)
}
