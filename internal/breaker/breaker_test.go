package breaker

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

type recordingObs struct {
	mu     sync.Mutex
	events []struct{ from, to State }
}

func (o *recordingObs) Transition(from, to State) {
	o.mu.Lock()
	o.events = append(o.events, struct{ from, to State }{from, to})
	o.mu.Unlock()
}

func (o *recordingObs) count(from, to State) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, e := range o.events {
		if e.from == from && e.to == to {
			n++
		}
	}
	return n
}

func TestOpenRecoversViaPeekThenAllow(t *testing.T) {
	clk := clock.NewFake(1_000_000)
	obs := &recordingObs{}
	cfg := Config{
		ConsecFailures: 5,
		MinRequests:    20,
		FailureRatio:   0.5,
		Window:         10 * time.Second,
		OpenFor:        5 * time.Second,
		MaxOpenFor:     60 * time.Second,
		JitterPct:      0, // deterministic cooldown for test
		HalfOpenProbes: 1,
		CloseAfter:     3,
	}
	b := New(cfg, clk, obs)

	// 1. Trip Closed -> Open on 5 consecutive failures.
	for i := 0; i < 5; i++ {
		if !b.Allow() {
			t.Fatalf("expected Allow()=true on closed breaker at step %d", i)
		}
		b.Record(false)
	}
	if b.State() != Open {
		t.Fatalf("expected State()==Open, got %v", b.State())
	}
	if b.Allow() {
		t.Fatal("expected Allow()=false immediately after tripping")
	}

	// 2. Advance clock past OpenFor -> State() peeks HalfOpen without mutating anything.
	clk.Advance(5*time.Second + time.Millisecond)
	for i := 0; i < 1000; i++ {
		if got := b.State(); got != HalfOpen {
			t.Fatalf("expected State()==HalfOpen after cooldown, got %v", got)
		}
	}
	if State(b.state.Load()) != Open {
		t.Fatalf("expected raw state to remain Open after 1000 peeks, got %v", State(b.state.Load()))
	}
	if b.probes.Load() != 0 || b.probeOK.Load() != 0 {
		t.Fatalf("expected probe counters untouched after peeks, got probes=%d probeOK=%d", b.probes.Load(), b.probeOK.Load())
	}
	if obs.count(Open, HalfOpen) != 0 {
		t.Fatalf("expected 0 Open->HalfOpen transitions after peeks, got %d", obs.count(Open, HalfOpen))
	}

	// 3. First Allow() performs Open->HalfOpen CAS once and acquires the single probe slot.
	if !b.Allow() {
		t.Fatal("expected first Allow() after cooldown to succeed")
	}
	if State(b.state.Load()) != HalfOpen {
		t.Fatalf("expected raw state HalfOpen after Allow(), got %v", State(b.state.Load()))
	}
	if obs.count(Open, HalfOpen) != 1 {
		t.Fatalf("expected exactly 1 Open->HalfOpen transition, got %d", obs.count(Open, HalfOpen))
	}

	// 4. Second concurrent Allow() is refused when HalfOpenProbes == 1.
	if b.Allow() {
		t.Fatal("expected second concurrent Allow() to be refused when HalfOpenProbes=1")
	}

	// 5. CloseAfter (3) probe successes -> Closed.
	b.Record(true) // 1/3
	for i := 0; i < 2; i++ {
		if !b.Allow() {
			t.Fatalf("expected Allow()=true for probe %d", i+2)
		}
		b.Record(true)
	}
	if b.State() != Closed || State(b.state.Load()) != Closed {
		t.Fatalf("expected breaker Closed after 3 probe successes, got %v", b.State())
	}
}

func TestRatioTripAndExponentialCooldown(t *testing.T) {
	clk := clock.NewFake(1_000_000)
	obs := &recordingObs{}
	cfg := Config{
		MinRequests:    10,
		FailureRatio:   0.5,
		ConsecFailures: 100, // disable consec trip to test ratio trip
		Window:         10 * time.Second,
		OpenFor:        2 * time.Second,
		MaxOpenFor:     6 * time.Second,
		JitterPct:      0,
		HalfOpenProbes: 1,
		CloseAfter:     2,
	}
	b := New(cfg, clk, obs)

	// 5 ok, 5 fail (interleaved so consec never hits) -> 10 total, 50% fail -> Open.
	for i := 0; i < 5; i++ {
		b.Allow()
		b.Record(true)
		b.Allow()
		b.Record(false)
	}
	if b.State() != Open {
		t.Fatalf("expected ratio trip to Open, got %v", b.State())
	}

	// Probe fails -> cooldown doubles 2s -> 4s
	clk.Advance(2 * time.Second)
	if !b.Allow() {
		t.Fatal("expected probe Allow()=true")
	}
	b.Record(false)
	if got := time.Duration(b.openFor.Load()); got != 4*time.Second {
		t.Fatalf("expected doubled cooldown 4s, got %v", got)
	}

	// Next probe fails -> cooldown doubles 4s -> 8s capped at MaxOpenFor (6s)
	clk.Advance(4 * time.Second)
	if !b.Allow() {
		t.Fatal("expected probe Allow()=true")
	}
	b.Record(false)
	if got := time.Duration(b.openFor.Load()); got != 6*time.Second {
		t.Fatalf("expected capped cooldown 6s, got %v", got)
	}
}

func Test64GoroutineCASRaceOnRecovery(t *testing.T) {
	clk := clock.NewFake(1_000_000)
	obs := &recordingObs{}
	cfg := Config{
		ConsecFailures: 1,
		OpenFor:        1 * time.Second,
		JitterPct:      0,
		HalfOpenProbes: 1,
		CloseAfter:     1,
	}
	b := New(cfg, clk, obs)
	b.Allow()
	b.Record(false) // Open

	clk.Advance(2 * time.Second)

	const goroutines = 64
	start := make(chan struct{})
	var allowed atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if b.Allow() {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if allowed.Load() != 1 {
		t.Fatalf("expected exactly 1 goroutine to win probe slot, got %d", allowed.Load())
	}
	if obs.count(Open, HalfOpen) != 1 {
		t.Fatalf("expected exactly 1 Open->HalfOpen transition, got %d", obs.count(Open, HalfOpen))
	}
}

func TestPropertyInvariantsUnderRandomOps(t *testing.T) {
	clk := clock.NewFake(1_000_000)
	b := New(DefaultConfig(), clk, nil)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				_ = b.State()
				if b.Allow() {
					switch rand.IntN(3) {
					case 0:
						b.Record(true)
					case 1:
						b.Record(false)
					case 2:
						b.Cancel()
					}
				}
				if b.probes.Load() < 0 {
					t.Errorf("negative probe count: %d", b.probes.Load())
					return
				}
				clk.Advance(100 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
}

func BenchmarkBreakerAllowRecordClosed(b *testing.B) {
	clk := clock.NewFake(1_000_000)
	brk := New(DefaultConfig(), clk, nil)

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if brk.Allow() {
				brk.Record(true)
			}
		}
	})
}

func BenchmarkBreakerStatePeek(b *testing.B) {
	clk := clock.NewFake(1_000_000)
	brk := New(DefaultConfig(), clk, nil)

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = brk.State()
		}
	})
}
