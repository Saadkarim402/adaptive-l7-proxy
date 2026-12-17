package balancer

import "math/rand/v2"

// P2C implements Power of Two Choices (least-connections among 2 random eligible backends).
// Uses lock-free per-thread math/rand/v2 and zero heap allocations.
type P2C struct{}

// Pick selects two distinct random eligible backends and returns the one with lower Load().
// If only one backend is eligible, it returns that backend immediately.
func (P2C) Pick(v View, eligible Mask) (int, bool) {
	n := v.Len()
	if n <= 0 || eligible == 0 {
		return 0, false
	}

	// Restrict mask to [0, n).
	var valid Mask
	if n >= 64 {
		valid = eligible
	} else {
		valid = Mask(uint64(eligible) & ((uint64(1) << n) - 1))
	}

	count := valid.Count()
	if count == 0 {
		return 0, false
	}
	if count == 1 {
		return nthSetBit(valid, 0), true
	}

	// Pick two distinct k1, k2 in [0, count) without allocating.
	k1 := rand.IntN(count)
	k2 := rand.IntN(count - 1)
	if k2 >= k1 {
		k2++
	}

	idx1 := nthSetBit(valid, k1)
	idx2 := nthSetBit(valid, k2)

	if v.Load(idx1) <= v.Load(idx2) {
		return idx1, true
	}
	return idx2, true
}
