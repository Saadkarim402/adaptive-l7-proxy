package local

import (
	"context"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

// Limiter implements ratelimit.Limiter on top of the pointer-free local Table,
// dividing the global policy rate by limit_divisor.
type Limiter struct {
	table   *Table
	clock   clock.Clock
	divisor int
}

// NewLimiter creates a local GCRA Limiter with the configured limit_divisor (>= 1).
func NewLimiter(t *Table, c clock.Clock, divisor int) *Limiter {
	if divisor < 1 {
		divisor = 1
	}
	if c == nil {
		c = clock.NewReal()
	}
	return &Limiter{
		table:   t,
		clock:   c,
		divisor: divisor,
	}
}

// Allow evaluates the rate-limit request locally with T, tau = ToGCRA(divisor).
func (l *Limiter) Allow(_ context.Context, r ratelimit.Request) (ratelimit.Decision, error) {
	if r.Policy == nil {
		return ratelimit.Decision{Allowed: true, Source: ratelimit.SourceLocal}, nil
	}
	cost := r.Cost
	if cost < 1 {
		cost = 1
	}
	T, tau := r.Policy.ToGCRA(l.divisor)
	h := l.table.Hash(r.Policy.Name, r.Key)
	now := l.clock.NowNano()
	ok, retryNs, rem := l.table.Take(h, now, T, tau, cost)

	resetNs := int64(0)
	if !ok && T > 0 {
		resetNs = tau
	}

	return ratelimit.Decision{
		Allowed:    ok,
		Limit:      r.Policy.Burst,
		Remaining:  rem,
		RetryAfter: time.Duration(retryNs),
		ResetAfter: time.Duration(resetNs),
		Source:     ratelimit.SourceLocal,
	}, nil
}
