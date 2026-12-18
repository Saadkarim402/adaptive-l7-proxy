package local

import (
	"hash/maphash"
	"sync"
	"sync/atomic"
)

const (
	numShards = 64
	probeLen  = 8
)

type slot struct {
	key uint64 // maphash of policy+subject; 0 reserved (remapped to 1)
	tat int64  // monotonic ns; tat <= now means logically empty/expired
}

type shard struct {
	mu    sync.Mutex
	slots []slot // pointer-free slice => Go GC never scans it
	mask  uint64
	evict uint64
	_     [16]byte // pad sizeof(shard) to 64 bytes
}

// Table is a fixed-size, pointer-free, 64-shard open-addressed GCRA table.
type Table struct {
	shards [numShards]shard
	seed   maphash.Seed
	evicts atomic.Uint64
}

// NewTable allocates a fixed Table with slotsPerShard (rounded up to power of 2, min 16).
func NewTable(slotsPerShard int) *Table {
	n := nextPow2(slotsPerShard)
	if n < 16 {
		n = 16
	}
	t := &Table{seed: maphash.MakeSeed()}
	for i := range t.shards {
		t.shards[i].slots = make([]slot, n)
		t.shards[i].mask = uint64(n - 1)
	}
	return t
}

// Hash computes a 64-bit hash for (policy, key), remapping 0 -> 1.
func (t *Table) Hash(policy, key string) uint64 {
	var h maphash.Hash
	h.SetSeed(t.seed)
	_, _ = h.WriteString(policy) // why: maphash.Hash.WriteString never returns an error
	_ = h.WriteByte(':')         // why: maphash.Hash.WriteByte never returns an error
	_, _ = h.WriteString(key)    // why: maphash.Hash.WriteString never returns an error
	v := h.Sum64()
	if v == 0 {
		return 1
	}
	return v
}

// Take applies GCRA for hash h at monotonic time now (ns).
// Returns (allowed, retryAfterNs, remaining). Zero heap allocations.
func (t *Table) Take(h uint64, now, T, tau, cost int64) (allowed bool, retryAfterNs, remaining int64) {
	if h == 0 {
		h = 1
	}
	s := &t.shards[h&(numShards-1)]
	s.mu.Lock()
	defer s.mu.Unlock()

	start := (h >> 6) & s.mask
	idx, reusableIdx, minTatIdx := -1, -1, -1
	var minTat int64

	for step := uint64(0); step < probeLen; step++ {
		pos := int((start + step) & s.mask)
		sl := s.slots[pos]
		if sl.key == h {
			idx = pos
			break
		}
		if reusableIdx == -1 && (sl.key == 0 || sl.tat <= now) {
			reusableIdx = pos
		}
		if minTatIdx == -1 || sl.tat < minTat {
			minTatIdx = pos
			minTat = sl.tat
		}
	}

	if idx == -1 {
		if reusableIdx != -1 {
			idx = reusableIdx
		} else {
			idx = minTatIdx
			s.evict++
			t.evicts.Add(1)
			s.slots[idx].tat = 0 // evicted slot starts fresh
		}
		s.slots[idx].key = h
	}

	tat := s.slots[idx].tat
	if tat < now {
		tat = now
	}
	if tat > now+tau {
		tat = now + tau
	}

	newTat := tat + cost*T
	allowAt := newTat - tau
	if now < allowAt {
		rem := int64(0)
		if T > 0 {
			rem = (tau - (tat - now)) / T
			if rem < 0 {
				rem = 0
			}
		}
		return false, allowAt - now, rem
	}

	s.slots[idx].tat = newTat
	rem := int64(0)
	if T > 0 {
		rem = (tau - (newTat - now)) / T
		if rem < 0 {
			rem = 0
		}
	}
	return true, 0, rem
}

// Evictions returns the total number of min-TAT evictions across all shards.
func (t *Table) Evictions() uint64 {
	return t.evicts.Load()
}

func nextPow2(v int) int {
	if v <= 1 {
		return 1
	}
	p := 1
	for p < v {
		p <<= 1
	}
	return p
}
