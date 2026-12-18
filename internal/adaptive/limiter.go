package adaptive

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Config configures a Limiter instance.
type Config struct {
	InitialLimit int
	Window       time.Duration
	Algorithm    Algorithm
}

// Limiter enforces dynamic concurrency limits using lock-free atomics on the hot path
// and a periodic control-plane Tick loop.
type Limiter struct {
	inflight    atomic.Int64
	limit       atomic.Int64
	maxInflight atomic.Int64
	drops       atomic.Int64
	hist        histogram
	window      time.Duration

	mu   sync.Mutex
	algo Algorithm
}

// NewLimiter constructs a Limiter with the given configuration.
func NewLimiter(cfg Config) *Limiter {
	initL := cfg.InitialLimit
	if initL < 1 {
		initL = 16
	}
	win := cfg.Window
	if win <= 0 {
		win = 250 * time.Millisecond
	}
	algo := cfg.Algorithm
	if algo == nil {
		algo = None{Max: initL}
	}
	l := &Limiter{
		window: win,
		algo:   algo,
	}
	l.limit.Store(int64(initL))
	return l
}

// TryAcquire attempts to claim one inflight concurrency slot without blocking.
// Callers must pair every true return with exactly one Release().
func (l *Limiter) TryAcquire() bool {
	for {
		cur := l.inflight.Load()
		if cur >= l.limit.Load() {
			l.drops.Add(1)
			return false
		}
		if l.inflight.CompareAndSwap(cur, cur+1) {
			l.recordMaxInflight(cur + 1)
			return true
		}
	}
}

func (l *Limiter) recordMaxInflight(v int64) {
	for {
		prev := l.maxInflight.Load()
		if v <= prev {
			return
		}
		if l.maxInflight.CompareAndSwap(prev, v) {
			return
		}
	}
}

// Observe records a request's RTT and outcome into the current window.
func (l *Limiter) Observe(rtt time.Duration, o Outcome) {
	switch o {
	case OutcomeSuccess:
		if rtt > 0 {
			l.hist.Record(rtt)
		}
	case OutcomeDropped:
		l.drops.Add(1)
	case OutcomeIgnore:
	}
}

// Release frees one inflight concurrency slot.
func (l *Limiter) Release() {
	l.inflight.Add(-1)
}

// Inflight returns the current number of inflight requests.
func (l *Limiter) Inflight() int64 {
	return l.inflight.Load()
}

// Limit returns the active concurrency limit.
func (l *Limiter) Limit() int64 {
	return l.limit.Load()
}

// Tick drains the current window metrics and updates the concurrency limit.
func (l *Limiter) Tick() {
	p50, count := l.hist.SwapAndQuantile(0.50)
	maxInf := int(l.maxInflight.Swap(l.inflight.Load()))
	drops := int(l.drops.Swap(0))

	l.mu.Lock()
	cur := int(l.limit.Load())
	next := l.algo.Update(Sample{
		RTT:         p50,
		MaxInflight: maxInf,
		Count:       count,
		Drops:       drops,
	}, cur)
	l.mu.Unlock()

	if next < 1 {
		next = 1
	}
	l.limit.Store(int64(next))
}

// Run executes Tick on every window interval until ctx is canceled.
func (l *Limiter) Run(ctx context.Context) {
	ticker := time.NewTicker(l.window)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.Tick()
		}
	}
}
