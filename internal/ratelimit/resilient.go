package ratelimit

import (
	"context"
	"errors"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

const defaultBulkheadCap = 512

// ResilientConfig configures a Resilient rate-limiter decorator.
type ResilientConfig struct {
	Primary     Limiter
	Fallback    Limiter
	Breaker     *breaker.Breaker
	Clock       clock.Clock
	Observer    Observer
	BulkheadCap int
}

// Resilient decorates a primary (Redis) Limiter with a circuit breaker,
// bounded concurrency bulkhead, strict per-call deadline, and local fallback.
// CONTRACT: Allow is a total function and never returns a non-nil error.
type Resilient struct {
	primary  Limiter
	fallback Limiter
	brk      *breaker.Breaker
	bulkhead chan struct{}
	clk      clock.Clock
	obs      Observer
}

// NewResilient constructs a Resilient decorator.
func NewResilient(cfg ResilientConfig) *Resilient {
	capB := cfg.BulkheadCap
	if capB <= 0 {
		capB = defaultBulkheadCap
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.NewReal()
	}
	obs := cfg.Observer
	if obs == nil {
		obs = NopObserver{}
	}
	return &Resilient{
		primary:  cfg.Primary,
		fallback: cfg.Fallback,
		brk:      cfg.Breaker,
		bulkhead: make(chan struct{}, capB),
		clk:      clk,
		obs:      obs,
	}
}

// Allow evaluates the rate limit via Redis when healthy, or falls back per policy.OnStoreFailure.
func (r *Resilient) Allow(ctx context.Context, req Request) (Decision, error) {
	if r.brk != nil && !r.brk.Allow() {
		return r.onFailure(ctx, req, ReasonBreakerOpen)
	}
	select {
	case r.bulkhead <- struct{}{}:
		defer func() { <-r.bulkhead }()
	default:
		if r.brk != nil {
			r.brk.Cancel()
		}
		return r.onFailure(ctx, req, ReasonBulkheadFull)
	}

	timeout := 5 * time.Millisecond
	if req.Policy != nil && req.Policy.RedisTimeout > 0 {
		timeout = req.Policy.RedisTimeout
	}
	start := r.clk.NowNano()
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	d, err := r.primary.Allow(rctx, req)
	elapsed := time.Duration(r.clk.NowNano() - start)
	r.obs.RedisDuration(elapsed, outcomeLabel(err))
	if r.brk != nil {
		r.brk.Record(err == nil)
	}
	if err != nil {
		return r.onFailure(ctx, req, reasonOf(err))
	}
	r.obs.Decision(policyName(req), d.Allowed, d.Source)
	return d, nil
}

func (r *Resilient) onFailure(ctx context.Context, req Request, why Reason) (Decision, error) {
	mode := LocalFallback
	if req.Policy != nil {
		mode = req.Policy.OnStoreFailure
	}
	pName := policyName(req)
	r.obs.Fallback(pName, why, mode)

	var d Decision
	switch mode {
	case FailOpen:
		d = Decision{Allowed: true, Source: SourceFailOpen}
	case FailClosed:
		d = Decision{Allowed: false, Source: SourceFailClosed}
	default:
		if r.fallback != nil {
			var err error
			d, err = r.fallback.Allow(ctx, req)
			if err != nil {
				d = Decision{Allowed: true, Source: SourceFailOpen}
			} else {
				d.Source = SourceLocal
			}
		} else {
			d = Decision{Allowed: true, Source: SourceFailOpen}
		}
	}
	r.obs.Decision(pName, d.Allowed, d.Source)
	return d, nil
}

func policyName(req Request) string {
	if req.Policy == nil {
		return ""
	}
	return req.Policy.Name
}

func outcomeLabel(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}

func reasonOf(err error) Reason {
	if errors.Is(err, context.DeadlineExceeded) {
		return ReasonTimeout
	}
	return ReasonError
}
