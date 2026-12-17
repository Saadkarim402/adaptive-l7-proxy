package balancer

import (
	"math/bits"
	"sync/atomic"
)

// RoundRobin distributes requests evenly across eligible backends using a cache-line-padded cursor.
type RoundRobin struct {
	cursor atomic.Uint64
	_      [56]byte // pad struct to 64 bytes to prevent false sharing
}

// Pick returns the next eligible backend index at or after cursor % n.
// Returns (0, false) iff eligible has no valid bits in [0, v.Len()).
func (rr *RoundRobin) Pick(v View, eligible Mask) (int, bool) {
	n := v.Len()
	if n <= 0 || eligible == 0 {
		return 0, false
	}
	if n > 64 {
		n = 64
	}

	// Mask out any bits >= n so only valid pool indices remain.
	var validMask uint64
	if n == 64 {
		validMask = uint64(eligible)
	} else {
		validMask = uint64(eligible) & ((uint64(1) << n) - 1)
	}
	if validMask == 0 {
		return 0, false
	}

	// Pick the k-th eligible backend modulo count so unhealthy gaps don't skew traffic
	// onto the next healthy backend.
	count := bits.OnesCount64(validMask)
	k := int((rr.cursor.Add(1) - 1) % uint64(count))
	return nthSetBit(Mask(validMask), k), true
}
