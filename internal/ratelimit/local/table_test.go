package local

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

func TestShardCacheLinePadding(t *testing.T) {
	if sz := unsafe.Sizeof(shard{}); sz%64 != 0 {
		t.Fatalf("expected sizeof(shard) %% 64 == 0, got %d", sz)
	}
}

func TestLimiterAppliesDivisor(t *testing.T) {
	pol := &ratelimit.Policy{
		Name:   "per_ip",
		Rate:   10,
		Period: 1 * time.Second,
		Burst:  3,
	}

	// Divisor = 1: T = 100ms -> 3 allowed, 4th rejected with retry ~100ms
	clk1 := clock.NewFake(1_000_000_000)
	lim1 := NewLimiter(NewTable(64), clk1, 1)
	for i := 0; i < 3; i++ {
		d, _ := lim1.Allow(context.Background(), ratelimit.Request{Policy: pol, Key: "1.2.3.4", Cost: 1})
		if !d.Allowed {
			t.Fatalf("divisor=1: expected burst req %d allowed", i+1)
		}
	}
	d4, _ := lim1.Allow(context.Background(), ratelimit.Request{Policy: pol, Key: "1.2.3.4", Cost: 1})
	if d4.Allowed || d4.RetryAfter != 100*time.Millisecond {
		t.Fatalf("divisor=1: expected 4th rejected with retry=100ms, got allowed=%v retry=%v", d4.Allowed, d4.RetryAfter)
	}

	// Divisor = 2: T = 200ms -> 3 allowed, 4th rejected with retry ~200ms
	clk2 := clock.NewFake(1_000_000_000)
	lim2 := NewLimiter(NewTable(64), clk2, 2)
	for i := 0; i < 3; i++ {
		d, _ := lim2.Allow(context.Background(), ratelimit.Request{Policy: pol, Key: "1.2.3.4", Cost: 1})
		if !d.Allowed {
			t.Fatalf("divisor=2: expected burst req %d allowed", i+1)
		}
	}
	d4b, _ := lim2.Allow(context.Background(), ratelimit.Request{Policy: pol, Key: "1.2.3.4", Cost: 1})
	if d4b.Allowed || d4b.RetryAfter != 200*time.Millisecond {
		t.Fatalf("divisor=2: expected 4th rejected with retry=200ms, got allowed=%v retry=%v", d4b.Allowed, d4b.RetryAfter)
	}

	// Sustained rate check over 10s of fake time with divisor=2 (rate/2 = 5/s => ~50 admissions)
	allowed := 0
	for step := 0; step < 200; step++ {
		clk2.Advance(50 * time.Millisecond) // 200 * 50ms = 10s
		d, _ := lim2.Allow(context.Background(), ratelimit.Request{Policy: pol, Key: "1.2.3.4", Cost: 1})
		if d.Allowed {
			allowed++
		}
	}
	if allowed < 48 || allowed > 53 {
		t.Fatalf("expected ~50 sustained admissions over 10s (rate=10, divisor=2), got %d", allowed)
	}
}

func TestFixedMemoryUnderUniqueKeyFlood(t *testing.T) {
	tbl := NewTable(256) // 64 * 256 = 16,384 slots fixed
	clk := clock.NewFake(1_000_000)

	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)

	const keys = 200_000 // large flood relative to 16k slots to force evictions without slow test
	for i := 0; i < keys; i++ {
		h := tbl.Hash("p", fmt.Sprintf("k-%d", i))
		tbl.Take(h, clk.NowNano(), 100_000_000, 300_000_000, 1)
	}

	runtime.GC()
	runtime.ReadMemStats(&mAfter)

	if tbl.Evictions() == 0 {
		t.Fatal("expected min-TAT evictions during unique-key flood")
	}
	// HeapInuse should stay flat (no table growth)
	if mAfter.HeapAlloc > mBefore.HeapAlloc+1024*1024 {
		t.Fatalf("unexpected heap growth during flood: before=%d after=%d", mBefore.HeapAlloc, mAfter.HeapAlloc)
	}
}

func TestConcurrentTableRace(t *testing.T) {
	tbl := NewTable(1024)
	clk := clock.NewFake(1_000_000)
	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				h := tbl.Hash("p", fmt.Sprintf("k-%d", (id+i)%50))
				tbl.Take(h, clk.NowNano(), 10_000_000, 50_000_000, 1)
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkLocalTableTake(b *testing.B) {
	tbl := NewTable(16384)
	hashes := make([]uint64, 1024)
	for i := range hashes {
		hashes[i] = tbl.Hash("p", fmt.Sprintf("k-%d", i))
	}

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			tbl.Take(hashes[i&1023], 1_000_000_000, 100_000, 300_000, 1)
			i++
		}
	})
}
