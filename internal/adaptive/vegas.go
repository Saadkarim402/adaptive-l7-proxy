package adaptive

import (
	"math"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

// VegasConfig configures the Vegas+AIMD adaptive concurrency algorithm.
type VegasConfig struct {
	Min          int
	Max          int
	MinSamples   int
	Backoff      float64
	WindowSize   int
	FloorWindows int
}

// VegasAIMD estimates backend queue depth via Little's Law (q = L * (1 - minRTT/RTT))
// and steers concurrency between dynamic alpha and beta thresholds.
type VegasAIMD struct {
	cfg  VegasConfig
	ring *minRTTRing
}

// NewVegasAIMD constructs a VegasAIMD controller with sensible defaults.
func NewVegasAIMD(clk clock.Clock, cfg VegasConfig) *VegasAIMD {
	if cfg.Min < 1 {
		cfg.Min = 1
	}
	if cfg.Max < cfg.Min {
		cfg.Max = cfg.Min
	}
	if cfg.MinSamples < 1 {
		cfg.MinSamples = 5
	}
	if cfg.Backoff <= 0 || cfg.Backoff >= 1 {
		cfg.Backoff = 0.8
	}
	return &VegasAIMD{
		cfg:  cfg,
		ring: newMinRTTRing(clk, cfg.WindowSize, cfg.FloorWindows),
	}
}

// Update computes the next concurrency limit from the current window sample.
func (v *VegasAIMD) Update(s Sample, current int) int {
	if s.Count < v.cfg.MinSamples || s.RTT <= 0 {
		if s.Drops > 0 {
			return clampInt(int(float64(current)*v.cfg.Backoff), v.cfg.Min, v.cfg.Max)
		}
		return clampInt(current, v.cfg.Min, v.cfg.Max)
	}

	minRTT := v.ring.Observe(s.RTT)
	v.ring.MaybeRebase(s.RTT)
	if minRTT <= 0 {
		return clampInt(current, v.cfg.Min, v.cfg.Max)
	}

	curF := float64(current)
	q := curF * (1.0 - float64(minRTT)/float64(s.RTT))
	lg := math.Max(1.0, math.Log10(curF))
	alpha := 3.0 * lg
	beta := 6.0 * lg

	var next int
	switch {
	case s.Drops > 0 || q > 2.0*beta:
		next = int(math.Floor(curF * v.cfg.Backoff))
	case s.MaxInflight*2 < current:
		next = current
	case q > beta:
		next = int(math.Floor(curF - lg))
	case q < alpha:
		next = int(math.Ceil(curF + lg))
	default:
		next = current
	}
	return clampInt(next, v.cfg.Min, v.cfg.Max)
}
