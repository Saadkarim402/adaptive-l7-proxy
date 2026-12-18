package upstream

import (
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/balancer"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

func TestPoolEligibleAndAdmit(t *testing.T) {
	b0 := &Backend{ID: "b0"}
	b0.Healthy.Store(true)
	b0.MaxLimit.Store(1)

	b1 := &Backend{ID: "b1"}
	b1.Healthy.Store(false) // unhealthy

	b2 := &Backend{ID: "b2"}
	b2.Healthy.Store(true)
	b2.MaxLimit.Store(1)
	b2.Inflight.Store(1) // at capacity

	pool := &Pool{
		Name:     "api",
		Backends: []*Backend{b0, b1, b2},
		Balancer: balancer.P2C{},
	}

	m := pool.Eligible()
	if !m.Has(0) || m.Has(1) || m.Has(2) {
		t.Fatalf("expected only b0 eligible, got mask %b", m)
	}

	picked, ok := pool.Admit(m)
	if !ok || picked != b0 {
		t.Fatalf("expected b0 admitted, got %v ok=%v", picked, ok)
	}
	if b0.Inflight.Load() != 1 {
		t.Fatalf("expected b0 inflight=1, got %d", b0.Inflight.Load())
	}

	// Second Admit on stale mask must see TryAcquire fail, clear bit, and return false
	if _, ok := pool.Admit(m); ok {
		t.Fatal("expected second Admit on full pool to return false")
	}

	b0.Release()
	if b0.Inflight.Load() != 0 {
		t.Fatalf("expected b0 inflight=0 after release, got %d", b0.Inflight.Load())
	}
}

func TestEligibleRecoversOpenBreaker(t *testing.T) {
	clk := clock.NewFake(1_000_000)
	brkCfg := breaker.Config{
		ConsecFailures: 2,
		OpenFor:        5 * time.Second,
		MaxOpenFor:     30 * time.Second,
		JitterPct:      0,
		HalfOpenProbes: 1,
		CloseAfter:     2,
	}
	b0 := &Backend{ID: "b0", Breaker: breaker.New(brkCfg, clk, nil)}
	b0.Healthy.Store(true)
	b0.MaxLimit.Store(10)

	pool := &Pool{
		Name:     "api",
		Backends: []*Backend{b0},
		Balancer: balancer.P2C{},
	}

	// 1. Trip b0's breaker to Open.
	for i := 0; i < 2; i++ {
		be, ok := pool.Admit(pool.Eligible())
		if !ok || be != b0 {
			t.Fatalf("expected b0 admitted at step %d", i)
		}
		be.Breaker.Record(false)
		be.Release()
	}

	// Before cooldown, mask bit must be clear.
	if m := pool.Eligible(); m.Has(0) {
		t.Fatalf("expected b0 excluded from Eligible while Open, got %b", m)
	}

	// 2. Advance fake clock past OpenFor -> Eligible() sets bit without consuming probe slot.
	clk.Advance(5*time.Second + time.Millisecond)
	m := pool.Eligible()
	if !m.Has(0) {
		t.Fatalf("expected b0 eligible after OpenFor elapsed, got %b", m)
	}

	// 3. First Admit performs Open->HalfOpen and holds the single probe slot.
	be, ok := pool.Admit(m)
	if !ok || be != b0 {
		t.Fatalf("expected b0 admitted for half-open probe")
	}
	if b0.Breaker.State() != breaker.HalfOpen {
		t.Fatalf("expected breaker HalfOpen after Admit, got %v", b0.Breaker.State())
	}

	// Second concurrent Admit must fail on Breaker.Allow() and roll back b0.Inflight!
	if _, ok := pool.Admit(pool.Eligible()); ok {
		t.Fatal("expected second Admit refused while single HalfOpen probe is in flight")
	}
	if b0.Inflight.Load() != 1 {
		t.Fatalf("expected b0.Inflight rolled back to 1, got %d", b0.Inflight.Load())
	}

	// 4. Probe failure -> reopens with doubled cooldown and bit cleared.
	be.Breaker.Record(false)
	be.Release()
	if b0.Inflight.Load() != 0 {
		t.Fatalf("expected inflight=0, got %d", b0.Inflight.Load())
	}
	if m := pool.Eligible(); m.Has(0) {
		t.Fatalf("expected b0 excluded after failed probe, got %b", m)
	}

	// 5. Advance past doubled cooldown (10s) -> 2 consecutive probe successes -> Closed.
	clk.Advance(10*time.Second + time.Millisecond)
	for i := 0; i < 2; i++ {
		be, ok := pool.Admit(pool.Eligible())
		if !ok {
			t.Fatalf("expected probe %d admitted", i+1)
		}
		be.Breaker.Record(true)
		be.Release()
	}
	if b0.Breaker.State() != breaker.Closed {
		t.Fatalf("expected breaker Closed after 2 probe successes, got %v", b0.Breaker.State())
	}
}

func BenchmarkPoolEligible16(b *testing.B) {
	backends := make([]*Backend, 16)
	for i := range backends {
		be := &Backend{ID: "b"}
		be.Healthy.Store(true)
		be.MaxLimit.Store(100)
		backends[i] = be
	}
	pool := &Pool{Name: "api", Backends: backends, Balancer: balancer.P2C{}}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if m := pool.Eligible(); m == 0 {
			b.Fatal("unexpected empty mask")
		}
	}
}
