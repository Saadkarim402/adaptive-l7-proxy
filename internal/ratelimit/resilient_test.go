package ratelimit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit/local"
)

type fakeRunner struct {
	fn func(ctx context.Context) ([]int64, error)
}

func (f *fakeRunner) Run(ctx context.Context, _ ratelimit.Script, _ []string, _ ...any) ([]int64, error) {
	return f.fn(ctx)
}

func testPolicy(mode ratelimit.FailureMode) *ratelimit.Policy {
	return &ratelimit.Policy{
		Name:           "api",
		Rate:           100,
		Period:         time.Second,
		Burst:          10,
		Algorithm:      ratelimit.GCRA{},
		OnStoreFailure: mode,
		RedisTimeout:   5 * time.Millisecond,
	}
}

func TestResilient_BreakerTripsAndFallsBack(t *testing.T) {
	clk := clock.NewFake(1_000_000_000)
	brk := breaker.New(breaker.Config{
		MinRequests:    2,
		ConsecFailures: 2,
		OpenFor:        time.Second,
		MaxOpenFor:     5 * time.Second,
	}, clk, nil)

	calls := 0
	runner := &fakeRunner{fn: func(_ context.Context) ([]int64, error) {
		calls++
		return nil, errors.New("redis down")
	}}
	primary := ratelimit.NewRedisLimiter(runner)
	fallback := local.NewLimiter(local.NewTable(16), clk, 1)

	res := ratelimit.NewResilient(ratelimit.ResilientConfig{
		Primary:  primary,
		Fallback: fallback,
		Breaker:  brk,
		Clock:    clk,
	})

	req := ratelimit.Request{Policy: testPolicy(ratelimit.LocalFallback), Key: "client-1", Cost: 1}
	for i := 0; i < 2; i++ {
		d, err := res.Allow(context.Background(), req)
		if err != nil {
			t.Fatalf("Resilient.Allow must never return error, got %v", err)
		}
		if d.Source != ratelimit.SourceLocal || !d.Allowed {
			t.Fatalf("expected local fallback allow, got %+v", d)
		}
	}
	if calls != 2 {
		t.Fatalf("expected 2 primary calls before breaker trips, got %d", calls)
	}

	// Breaker is now Open: primary must NOT be called.
	d, err := res.Allow(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if calls != 2 || d.Source != ratelimit.SourceLocal {
		t.Fatalf("expected breaker to short-circuit to local fallback, calls=%d d=%+v", calls, d)
	}
}

func TestResilient_FailureModes(t *testing.T) {
	clk := clock.NewFake(1_000_000_000)
	runner := &fakeRunner{fn: func(_ context.Context) ([]int64, error) {
		return nil, context.DeadlineExceeded
	}}
	res := ratelimit.NewResilient(ratelimit.ResilientConfig{
		Primary: ratelimit.NewRedisLimiter(runner),
		Clock:   clk,
	})

	dOpen, err := res.Allow(context.Background(), ratelimit.Request{Policy: testPolicy(ratelimit.FailOpen), Key: "k", Cost: 1})
	if err != nil || !dOpen.Allowed || dOpen.Source != ratelimit.SourceFailOpen {
		t.Fatalf("expected FailOpen allow, got %+v err=%v", dOpen, err)
	}

	dClosed, err := res.Allow(context.Background(), ratelimit.Request{Policy: testPolicy(ratelimit.FailClosed), Key: "k", Cost: 1})
	if err != nil || dClosed.Allowed || dClosed.Source != ratelimit.SourceFailClosed {
		t.Fatalf("expected FailClosed deny, got %+v err=%v", dClosed, err)
	}
}
