package breaker

import (
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

// State represents the circuit breaker state.
type State uint32

const (
	Closed State = iota
	Open
	HalfOpen
)

// String returns a human-readable state name.
func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

// Observer receives real state transitions (not State() peeks).
type Observer interface {
	Transition(from, to State)
}

// NopObserver discards all transition events.
type NopObserver struct{}

// Transition implements Observer as a no-op.
func (NopObserver) Transition(_, _ State) {}

// Config configures circuit breaker thresholds, cooldowns, and probe counts.
type Config struct {
	MinRequests    int
	FailureRatio   float64
	ConsecFailures int
	Window         time.Duration
	OpenFor        time.Duration
	MaxOpenFor     time.Duration
	JitterPct      float64
	HalfOpenProbes int
	CloseAfter     int
}

// DefaultConfig returns sensible backend circuit breaker defaults (LLD §3.5).
func DefaultConfig() Config {
	return Config{
		MinRequests:    20,
		FailureRatio:   0.5,
		ConsecFailures: 5,
		Window:         10 * time.Second,
		OpenFor:        5 * time.Second,
		MaxOpenFor:     60 * time.Second,
		JitterPct:      0.2,
		HalfOpenProbes: 1,
		CloseAfter:     3,
	}
}

// Breaker is a lock-free, atomic circuit breaker using the State pattern.
type Breaker struct {
	cfg      Config
	clock    clock.Clock
	obs      Observer
	state    atomic.Uint32
	openedAt atomic.Int64
	openFor  atomic.Int64
	probes   atomic.Int32
	probeOK  atomic.Int32
	consec   atomic.Int32
	win      window
}

// New constructs a Breaker in the Closed state with normalized config defaults.
func New(cfg Config, clk clock.Clock, obs Observer) *Breaker {
	applyDefaults(&cfg)
	if clk == nil {
		clk = clock.NewReal()
	}
	if obs == nil {
		obs = NopObserver{}
	}
	b := &Breaker{
		cfg:   cfg,
		clock: clk,
		obs:   obs,
	}
	b.openFor.Store(cfg.OpenFor.Nanoseconds())
	b.win.init(cfg.Window)
	return b
}

func applyDefaults(cfg *Config) {
	d := DefaultConfig()
	if cfg.MinRequests <= 0 {
		cfg.MinRequests = d.MinRequests
	}
	if cfg.FailureRatio <= 0 {
		cfg.FailureRatio = d.FailureRatio
	}
	if cfg.ConsecFailures <= 0 {
		cfg.ConsecFailures = d.ConsecFailures
	}
	if cfg.Window <= 0 {
		cfg.Window = d.Window
	}
	if cfg.OpenFor <= 0 {
		cfg.OpenFor = d.OpenFor
	}
	if cfg.MaxOpenFor <= 0 {
		cfg.MaxOpenFor = d.MaxOpenFor
	}
	if cfg.MaxOpenFor < cfg.OpenFor {
		cfg.MaxOpenFor = cfg.OpenFor
	}
	if cfg.HalfOpenProbes <= 0 {
		cfg.HalfOpenProbes = d.HalfOpenProbes
	}
	if cfg.CloseAfter <= 0 {
		cfg.CloseAfter = d.CloseAfter
	}
}

// State returns the effective breaker state without mutating any state or probe counters.
// If raw state is Open and cooldown has elapsed, it returns HalfOpen so Pool.Eligible()
// keeps the backend selectable for probing.
func (b *Breaker) State() State {
	s := State(b.state.Load())
	if s == Open && b.clock.NowNano() >= b.openedAt.Load()+b.openFor.Load() {
		return HalfOpen
	}
	return s
}

// Allow checks if a request may proceed, performing Open->HalfOpen CAS or acquiring
// a half-open probe slot when needed.
func (b *Breaker) Allow() bool {
	s := State(b.state.Load())
	return states[s].allow(b, b.clock.NowNano())
}

// Record records the outcome of a request admitted by Allow().
func (b *Breaker) Record(ok bool) {
	s := State(b.state.Load())
	states[s].record(b, b.clock.NowNano(), ok)
}

// Cancel returns an unused half-open probe slot when a caller bails before sending.
func (b *Breaker) Cancel() {
	if State(b.state.Load()) == HalfOpen {
		for {
			cur := b.probes.Load()
			if cur <= 0 {
				return
			}
			if b.probes.CompareAndSwap(cur, cur-1) {
				return
			}
		}
	}
}

func (b *Breaker) releaseProbe() {
	for {
		cur := b.probes.Load()
		if cur <= 0 {
			return
		}
		if b.probes.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

func (b *Breaker) jitteredDuration(base time.Duration) time.Duration {
	if b.cfg.JitterPct <= 0 {
		return base
	}
	// Factor in [1 - jitter, 1 + jitter]
	factor := 1.0 + (rand.Float64()*2.0-1.0)*b.cfg.JitterPct
	d := time.Duration(float64(base) * factor)
	if d > b.cfg.MaxOpenFor {
		d = b.cfg.MaxOpenFor
	}
	if d < time.Millisecond {
		d = time.Millisecond
	}
	return d
}
