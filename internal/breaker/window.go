package breaker

import (
	"sync/atomic"
	"time"
)

const numBuckets = 10

type bucket struct {
	epoch atomic.Int64
	ok    atomic.Uint32
	fail  atomic.Uint32
}

// window tracks request outcomes across a fixed ring of 10 time buckets.
type window struct {
	bucketNs int64
	buckets  [numBuckets]bucket
}

func (w *window) init(dur time.Duration) {
	bNs := dur.Nanoseconds() / numBuckets
	if bNs <= 0 {
		bNs = 1
	}
	w.bucketNs = bNs
	for i := range w.buckets {
		w.buckets[i].epoch.Store(-1)
	}
}

func (w *window) record(now int64, ok bool) (total, failures uint32) {
	ep := now / w.bucketNs
	idx := int(ep % numBuckets)
	if idx < 0 {
		idx += numBuckets
	}

	b := &w.buckets[idx]
	for {
		curEp := b.epoch.Load()
		if curEp == ep {
			break
		}
		if curEp > ep {
			// Stale concurrent timestamp behind current epoch; ignore
			break
		}
		if b.epoch.CompareAndSwap(curEp, ep) {
			b.ok.Store(0)
			b.fail.Store(0)
			break
		}
	}

	if ok {
		b.ok.Add(1)
	} else {
		b.fail.Add(1)
	}

	minEp := ep - numBuckets + 1
	for i := range w.buckets {
		bi := &w.buckets[i]
		if bi.epoch.Load() >= minEp {
			o := bi.ok.Load()
			f := bi.fail.Load()
			total += o + f
			failures += f
		}
	}
	return total, failures
}

func (w *window) reset() {
	for i := range w.buckets {
		w.buckets[i].epoch.Store(-1)
		w.buckets[i].ok.Store(0)
		w.buckets[i].fail.Store(0)
	}
}
