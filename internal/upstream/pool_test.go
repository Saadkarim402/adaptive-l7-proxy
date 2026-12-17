package upstream

import (
	"testing"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/balancer"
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
