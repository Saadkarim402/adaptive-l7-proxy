package balancer

import "math/bits"

// Mask is a 64-bit bitmask where bit i == 1 indicates backend i is eligible.
// Pools are bounded to <= 64 backends so eligibility checks fit in a single register.
type Mask uint64

// Has reports whether backend index i is eligible in the mask.
func (m Mask) Has(i int) bool {
	if i < 0 || i >= 64 {
		return false
	}
	return (uint64(m) & (uint64(1) << i)) != 0
}

// Set marks backend index i as eligible and returns the updated mask.
func (m Mask) Set(i int) Mask {
	if i < 0 || i >= 64 {
		return m
	}
	return Mask(uint64(m) | (uint64(1) << i))
}

// Clear removes backend index i from the mask and returns the updated mask.
func (m Mask) Clear(i int) Mask {
	if i < 0 || i >= 64 {
		return m
	}
	return Mask(uint64(m) &^ (uint64(1) << i))
}

// Count returns the number of eligible backends in the mask.
func (m Mask) Count() int {
	return bits.OnesCount64(uint64(m))
}

// View is the consumer-side interface implemented by upstream.Pool.
type View interface {
	Len() int
	Load(i int) int64
}

// Balancer selects an eligible backend index from v according to eligible.
// Returns (0, false) if no eligible backend exists.
type Balancer interface {
	Pick(v View, eligible Mask) (idx int, ok bool)
}

// nthSetBit returns the index of the k-th set bit (0-indexed) in m.
// Caller must ensure 0 <= k < bits.OnesCount64(uint64(m)).
func nthSetBit(m Mask, k int) int {
	x := uint64(m)
	for i := 0; i < k; i++ {
		x &= x - 1 // clear lowest set bit
	}
	return bits.TrailingZeros64(x)
}
