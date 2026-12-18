package adaptive

import "time"

// Outcome classifies the result of an admitted request for adaptive concurrency control.
type Outcome uint8

const (
	// OutcomeSuccess indicates a normal response whose RTT should feed the controller.
	OutcomeSuccess Outcome = iota
	// OutcomeDropped indicates the request was rejected or timed out due to overload.
	OutcomeDropped
	// OutcomeIgnore indicates an outcome that should not skew RTT or drop signals (e.g., 4xx).
	OutcomeIgnore
)

// Sample summarizes one control-loop window of observed traffic.
type Sample struct {
	RTT         time.Duration
	MaxInflight int
	Count       int
	Drops       int
}

// Algorithm computes the next concurrency limit from a window sample and current limit.
type Algorithm interface {
	Update(s Sample, current int) (next int)
}

// None is a no-op algorithm that pins the concurrency limit at Max.
type None struct {
	Max int
}

// Update always returns n.Max.
func (n None) Update(_ Sample, _ int) int {
	return n.Max
}
