package clock

import (
	"sync/atomic"
	"time"
)

// Clock provides monotonic readings in nanoseconds for duration and rate calculations.
type Clock interface {
	// NowNano returns a monotonic reading in nanoseconds.
	NowNano() int64
}

// Real implements Clock using the process start reference and time.Since.
type Real struct {
	start time.Time
}

// NewReal creates a new Real clock with the current timestamp as baseline.
func NewReal() *Real {
	return &Real{start: time.Now()}
}

// NowNano returns nanoseconds elapsed since clock creation.
func (r *Real) NowNano() int64 {
	return time.Since(r.start).Nanoseconds()
}

// Fake implements Clock for deterministic testing without time.Sleep.
type Fake struct {
	ns atomic.Int64
}

// NewFake creates a new Fake clock initialized to the given nanosecond timestamp.
func NewFake(initialNano int64) *Fake {
	f := &Fake{}
	f.ns.Store(initialNano)
	return f
}

// NowNano returns the current simulated nanosecond timestamp.
func (f *Fake) NowNano() int64 {
	return f.ns.Load()
}

// Advance advances the simulated time by d.
func (f *Fake) Advance(d time.Duration) {
	f.ns.Add(d.Nanoseconds())
}

// Set sets the simulated time directly to nano.
func (f *Fake) Set(nano int64) {
	f.ns.Store(nano)
}
