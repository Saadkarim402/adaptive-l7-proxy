package adaptive

import (
	"math/bits"
	"sync/atomic"
	"time"
)

const (
	numBuckets   = 64
	unitNanos    = int64(100_000) // 100µs base unit -> max bucket covers ~6.55s
	maxLogBucket = 15
)

// histogram is a lock-free, zero-allocation 64-bucket log-scale RTT histogram
// (4 sub-buckets per power of 2, giving <=12.5% worst-case quantization error).
type histogram struct {
	buckets [numBuckets]atomic.Uint64
}

// Record increments the bucket corresponding to d.
func (h *histogram) Record(d time.Duration) {
	h.buckets[bucketFor(d)].Add(1)
}

// SwapAndQuantile atomically drains all buckets into a stack buffer and returns
// the estimated quantile q (e.g., 0.50 for p50) and total sample count.
func (h *histogram) SwapAndQuantile(q float64) (time.Duration, int) {
	var snap [numBuckets]uint64
	var total uint64
	for i := range h.buckets {
		c := h.buckets[i].Swap(0)
		snap[i] = c
		total += c
	}
	if total == 0 {
		return 0, 0
	}

	target := uint64(float64(total)*q + 0.999999)
	if target == 0 {
		target = 1
	}
	var cum uint64
	for i, c := range snap {
		cum += c
		if cum >= target {
			return bucketMidpoint(i), int(total)
		}
	}
	return bucketMidpoint(numBuckets - 1), int(total)
}

func bucketFor(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	u := uint64(d.Nanoseconds() / unitNanos)
	if u <= 1 {
		return 0
	}
	b := bits.Len64(u) - 1
	if b > maxLogBucket {
		return numBuckets - 1
	}
	if b == 1 {
		return 4 + int(u-2)
	}
	sub := int((u - (uint64(1) << b)) >> (b - 2))
	return b*4 + sub
}

func bucketMidpoint(idx int) time.Duration {
	if idx <= 0 {
		return time.Duration(unitNanos)
	}
	b := idx / 4
	sub := idx % 4
	if b == 1 {
		u := 2 + sub
		return time.Duration(u) * time.Duration(unitNanos)
	}
	width := 1 << (b - 2)
	lo := (1 << b) + sub*width
	mid := lo + width/2
	return time.Duration(mid) * time.Duration(unitNanos)
}
