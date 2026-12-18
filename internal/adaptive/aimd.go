package adaptive

import "time"

// AIMD implements classic Additive Increase / Multiplicative Decrease concurrency control.
type AIMD struct {
	Min          int
	Max          int
	MinSamples   int
	Step         int
	Backoff      float64
	RTTThreshold time.Duration
}

// Update adjusts the concurrency limit using AIMD rules.
func (a *AIMD) Update(s Sample, current int) int {
	if s.Count < a.MinSamples {
		return clampInt(current, a.Min, a.Max)
	}
	backoff := a.Backoff
	if backoff <= 0 || backoff >= 1 {
		backoff = 0.8
	}
	if s.Drops > 0 || (a.RTTThreshold > 0 && s.RTT > a.RTTThreshold) {
		next := int(float64(current) * backoff)
		return clampInt(next, a.Min, a.Max)
	}
	if s.MaxInflight*2 < current {
		return clampInt(current, a.Min, a.Max)
	}
	step := a.Step
	if step < 1 {
		step = 1
	}
	return clampInt(current+step, a.Min, a.Max)
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if maxV > 0 && v > maxV {
		return maxV
	}
	return v
}
