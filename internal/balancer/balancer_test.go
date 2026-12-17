package balancer

import (
	"sync"
	"testing"
	"unsafe"
)

type fakeView struct {
	loads []int64
}

func (f fakeView) Len() int         { return len(f.loads) }
func (f fakeView) Load(i int) int64 { return f.loads[i] }

func TestRoundRobinCacheLinePadding(t *testing.T) {
	if sz := unsafe.Sizeof(RoundRobin{}); sz%64 != 0 {
		t.Fatalf("expected RoundRobin size to be a multiple of 64 bytes, got %d", sz)
	}
}

func TestMaskOperations(t *testing.T) {
	var m Mask
	m = m.Set(0).Set(63).Set(10)
	if m.Count() != 3 {
		t.Fatalf("expected Count=3, got %d", m.Count())
	}
	if !m.Has(0) || !m.Has(63) || !m.Has(10) || m.Has(1) {
		t.Fatalf("unexpected mask bits: %b", m)
	}
	m = m.Clear(10)
	if m.Has(10) || m.Count() != 2 {
		t.Fatalf("expected bit 10 cleared, got count=%d", m.Count())
	}
	// Out-of-bounds should be safe no-ops
	if m.Has(-1) || m.Has(64) {
		t.Fatal("expected out-of-bounds Has to be false")
	}
}

func TestEmptyMaskReturnsFalse(t *testing.T) {
	v := fakeView{loads: make([]int64, 4)}
	rr := &RoundRobin{}
	p2c := P2C{}

	if _, ok := rr.Pick(v, 0); ok {
		t.Fatal("RoundRobin.Pick should return ok=false on empty mask")
	}
	if _, ok := p2c.Pick(v, 0); ok {
		t.Fatal("P2C.Pick should return ok=false on empty mask")
	}
}

func Test64BackendEdgeCase(t *testing.T) {
	loads := make([]int64, 64)
	loads[63] = 0
	for i := 0; i < 63; i++ {
		loads[i] = 100
	}
	v := fakeView{loads: loads}

	var only63 Mask
	only63 = only63.Set(63)

	rr := &RoundRobin{}
	if idx, ok := rr.Pick(v, only63); !ok || idx != 63 {
		t.Fatalf("RR expected idx=63, got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := (P2C{}).Pick(v, only63); !ok || idx != 63 {
		t.Fatalf("P2C expected idx=63, got idx=%d ok=%v", idx, ok)
	}

	all := ^Mask(0)
	for i := 0; i < 200; i++ {
		idx, ok := rr.Pick(v, all)
		if !ok || idx < 0 || idx >= 64 {
			t.Fatalf("RR out of range: idx=%d ok=%v", idx, ok)
		}
		idx2, ok2 := (P2C{}).Pick(v, all)
		if !ok2 || idx2 < 0 || idx2 >= 64 {
			t.Fatalf("P2C out of range: idx=%d ok=%v", idx2, ok2)
		}
	}
}

func TestRoundRobinFairUnderConcurrency(t *testing.T) {
	v := fakeView{loads: make([]int64, 4)}
	rr := &RoundRobin{}
	// Mask allows backends 0, 2, 3 (skips 1)
	eligible := Mask(0).Set(0).Set(2).Set(3)

	const workers = 16
	const iters = 1500 // total 24,000 picks => 8,000 each
	var mu sync.Mutex
	counts := make([]int, 4)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]int, 4)
			for i := 0; i < iters; i++ {
				idx, ok := rr.Pick(v, eligible)
				if !ok || idx == 1 {
					t.Errorf("unexpected pick: idx=%d ok=%v", idx, ok)
					return
				}
				local[idx]++
			}
			mu.Lock()
			for k, c := range local {
				counts[k] += c
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	if counts[1] != 0 {
		t.Fatalf("ineligible backend 1 was picked %d times", counts[1])
	}
	for _, idx := range []int{0, 2, 3} {
		// Each of the 3 eligible backends should get ~8000 picks (allow small wrap tolerance)
		if counts[idx] < 7500 || counts[idx] > 8500 {
			t.Fatalf("unfair RR distribution for backend %d: %v", idx, counts)
		}
	}
}

func TestP2CPicksLowerLoad(t *testing.T) {
	// 2 eligible backends: 0 has load 100, 1 has load 1. P2C must ALWAYS pick 1.
	v := fakeView{loads: []int64{100, 1}}
	eligible := Mask(0).Set(0).Set(1)
	p2c := P2C{}

	for i := 0; i < 100; i++ {
		idx, ok := p2c.Pick(v, eligible)
		if !ok || idx != 1 {
			t.Fatalf("expected P2C to pick lower-load backend 1, got idx=%d ok=%v", idx, ok)
		}
	}
}

func BenchmarkRoundRobinPick(b *testing.B) {
	v := &fakeView{loads: make([]int64, 16)}
	rr := &RoundRobin{}
	eligible := Mask(0xFFFF)

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, ok := rr.Pick(v, eligible); !ok {
				b.Fatal("unexpected empty pick")
			}
		}
	})
}

func BenchmarkP2CPick(b *testing.B) {
	v := &fakeView{loads: make([]int64, 16)}
	p2c := P2C{}
	eligible := Mask(0xFFFF)

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, ok := p2c.Pick(v, eligible); !ok {
				b.Fatal("unexpected empty pick")
			}
		}
	})
}
