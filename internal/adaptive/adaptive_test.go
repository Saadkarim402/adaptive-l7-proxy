package adaptive

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

func TestHistogramQuantileAccuracy(t *testing.T) {
	var h histogram
	targets := []time.Duration{
		500 * time.Microsecond,
		2 * time.Millisecond,
		15 * time.Millisecond,
		120 * time.Millisecond,
		900 * time.Millisecond,
	}
	for _, d := range targets {
		for i := 0; i < 100; i++ {
			h.Record(d)
		}
	}
	p50, count := h.SwapAndQuantile(0.50)
	if count != 500 {
		t.Fatalf("got count=%d, want 500", count)
	}
	// Median of the 5 equal groups is 15ms; verify within +/-12%.
	want := float64(15 * time.Millisecond)
	errPct := math.Abs(float64(p50)-want) / want
	if errPct > 0.125 {
		t.Fatalf("p50=%v outside 12.5%% of %v (err=%.3f)", p50, 15*time.Millisecond, errPct)
	}
	if _, after := h.SwapAndQuantile(0.50); after != 0 {
		t.Fatalf("expected empty histogram after swap, got count=%d", after)
	}
}

func TestVegasAIMD_ProbeHoldAndBackoff(t *testing.T) {
	clk := clock.NewFake(0)
	v := NewVegasAIMD(clk, VegasConfig{
		Min:          4,
		Max:          100,
		MinSamples:   5,
		Backoff:      0.8,
		WindowSize:   16,
		FloorWindows: 5,
	})

	// App-limited: MaxInflight*2 < current -> hold steady.
	next := v.Update(Sample{RTT: 10 * time.Millisecond, MaxInflight: 5, Count: 20}, 20)
	if next != 20 {
		t.Fatalf("app-limited should hold at 20, got %d", next)
	}

	// Low queue (RTT == minRTT) with high inflight -> probe upward.
	next = v.Update(Sample{RTT: 10 * time.Millisecond, MaxInflight: 18, Count: 20}, 20)
	if next <= 20 {
		t.Fatalf("expected probe upward from 20, got %d", next)
	}

	// Severe queueing (RTT = 10x minRTT -> q = 18 > 2*beta) -> multiplicative backoff.
	next = v.Update(Sample{RTT: 100 * time.Millisecond, MaxInflight: 20, Count: 20}, 20)
	if next != 16 {
		t.Fatalf("expected backoff to 16, got %d", next)
	}

	// Drops trigger backoff even with low RTT.
	next = v.Update(Sample{RTT: 10 * time.Millisecond, MaxInflight: 16, Count: 20, Drops: 1}, 20)
	if next != 16 {
		t.Fatalf("expected drop backoff to 16, got %d", next)
	}
}

func TestMinRTTRingRebase(t *testing.T) {
	clk := clock.NewFake(0)
	r := newMinRTTRing(clk, 8, 3)
	r.Observe(10 * time.Millisecond)
	for i := 0; i < 3; i++ {
		r.Observe(50 * time.Millisecond)
		r.MaybeRebase(50 * time.Millisecond)
	}
	if got := r.Min(); got != 50*time.Millisecond {
		t.Fatalf("expected minRTT to rebase to 50ms, got %v", got)
	}
}

func TestAIMD(t *testing.T) {
	a := &AIMD{Min: 2, Max: 50, MinSamples: 5, Step: 2, Backoff: 0.5, RTTThreshold: 40 * time.Millisecond}
	if got := a.Update(Sample{RTT: 10 * time.Millisecond, MaxInflight: 10, Count: 10}, 10); got != 12 {
		t.Fatalf("expected additive increase to 12, got %d", got)
	}
	if got := a.Update(Sample{RTT: 60 * time.Millisecond, MaxInflight: 12, Count: 12}, 12); got != 6 {
		t.Fatalf("expected multiplicative backoff to 6, got %d", got)
	}
}

func TestLimiterConcurrencyAndRunStop(t *testing.T) {
	clk := clock.NewFake(0)
	algo := NewVegasAIMD(clk, VegasConfig{Min: 2, Max: 32, MinSamples: 5})
	lim := NewLimiter(Config{InitialLimit: 8, Window: 10 * time.Millisecond, Algorithm: algo})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		lim.Run(ctx)
		close(done)
	}()

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if lim.TryAcquire() {
					lim.Observe(12*time.Millisecond, OutcomeSuccess)
					lim.Release()
				}
			}
		}()
	}
	wg.Wait()
	lim.Tick()
	if got := lim.Inflight(); got != 0 {
		t.Fatalf("expected 0 inflight after wg.Wait, got %d", got)
	}
	cancel()
	<-done
}

func BenchmarkLimiterTryAcquireRelease(b *testing.B) {
	lim := NewLimiter(Config{InitialLimit: 1024, Algorithm: None{Max: 1024}})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if lim.TryAcquire() {
			lim.Observe(5*time.Millisecond, OutcomeSuccess)
			lim.Release()
		}
	}
}
