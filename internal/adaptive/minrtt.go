package adaptive

import (
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
)

// minRTTRing tracks the sliding minimum RTT across a bounded window of samples
// and rebases the floor if RTT stays elevated for floorWindows consecutive ticks.
type minRTTRing struct {
	clk          clock.Clock
	samples      []time.Duration
	head         int
	count        int
	floorWindows int
	elevated     int
}

func newMinRTTRing(clk clock.Clock, size, floorWindows int) *minRTTRing {
	if size < 1 {
		size = 16
	}
	if floorWindows < 1 {
		floorWindows = 20
	}
	if clk == nil {
		clk = clock.NewReal()
	}
	return &minRTTRing{
		clk:          clk,
		samples:      make([]time.Duration, size),
		floorWindows: floorWindows,
	}
}

func (r *minRTTRing) Observe(rtt time.Duration) time.Duration {
	if rtt <= 0 {
		return r.Min()
	}
	r.samples[r.head] = rtt
	r.head = (r.head + 1) % len(r.samples)
	if r.count < len(r.samples) {
		r.count++
	}
	return r.Min()
}

func (r *minRTTRing) Min() time.Duration {
	var minV time.Duration
	for i := 0; i < r.count; i++ {
		v := r.samples[i]
		if v > 0 && (minV == 0 || v < minV) {
			minV = v
		}
	}
	return minV
}

// MaybeRebase resets the ring to currentRTT if RTT has remained > 1.25x minRTT
// for floorWindows consecutive ticks, preventing a stale low baseline.
func (r *minRTTRing) MaybeRebase(currentRTT time.Duration) {
	if currentRTT <= 0 {
		return
	}
	minV := r.Min()
	if minV == 0 {
		return
	}
	if currentRTT > minV+(minV/4) {
		r.elevated++
		if r.elevated >= r.floorWindows {
			for i := range r.samples {
				r.samples[i] = 0
			}
			r.samples[0] = currentRTT
			r.head = 1 % len(r.samples)
			r.count = 1
			r.elevated = 0
		}
		return
	}
	r.elevated = 0
}
