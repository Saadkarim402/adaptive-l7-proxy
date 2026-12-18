package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

type capBackend struct {
	sem       chan struct{}
	serviceNs atomic.Int64
	failAll   atomic.Bool
	srv       *httptest.Server
}

func newCapBackend(workers int, service time.Duration) *capBackend {
	cb := &capBackend{sem: make(chan struct{}, workers)}
	cb.serviceNs.Store(service.Nanoseconds())
	cb.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/ping" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok")) // why: test backend payload
			return
		}
		if cb.failAll.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		select {
		case cb.sem <- struct{}{}:
			defer func() { <-cb.sem }()
		case <-r.Context().Done():
			return
		}
		d := time.Duration(cb.serviceNs.Load())
		if r.URL.Path == "/slow" {
			d = 120 * time.Millisecond
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok")) // why: test backend payload
		case <-r.Context().Done():
		}
	}))
	return cb
}

func (cb *capBackend) Close() { cb.srv.Close() }

type benchResult struct {
	name       string
	offeredRPS int
	okCount    int
	shedCount  int
	errCount   int
	p50        time.Duration
	p99        time.Duration
}

func runOpenLoop(client *http.Client, targetURL string, rps int, dur time.Duration, apiKeyFn func(i int) string, pathFn func(i int) string) benchResult {
	interval := time.Second / time.Duration(rps)
	total := int(dur / interval)

	var mu sync.Mutex
	latencies := make([]time.Duration, 0, total)
	var okC, shedC, errC atomic.Int64
	var wg sync.WaitGroup

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for i := 0; i < total; i++ {
		<-ticker.C
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, targetURL+pathFn(idx), nil) // why: static valid test URL
			if apiKeyFn != nil {
				req.Header.Set("X-Api-Key", apiKeyFn(idx))
			}
			start := time.Now()
			resp, err := client.Do(req)
			elapsed := time.Since(start)
			if err != nil {
				errC.Add(1)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body) // why: drain response body for conn reuse
			_ = resp.Body.Close()                 // why: close response body
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				okC.Add(1)
				mu.Lock()
				latencies = append(latencies, elapsed)
				mu.Unlock()
			} else if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
				shedC.Add(1)
			} else {
				errC.Add(1)
			}
		}(i)
	}
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	var p50, p99 time.Duration
	if n := len(latencies); n > 0 {
		p50 = latencies[n*50/100]
		p99 = latencies[min(n-1, n*99/100)]
	}
	return benchResult{
		offeredRPS: rps,
		okCount:    int(okC.Load()),
		shedCount:  int(shedC.Load()),
		errCount:   int(errC.Load()),
		p50:        p50,
		p99:        p99,
	}
}

func TestBenchmarkSuiteB0toB7(t *testing.T) {
	if os.Getenv("BENCH_E2E") != "1" {
		t.Skip("set BENCH_E2E=1 to run open-loop B0-B7 mockbackend benchmarks")
	}

	be1 := newCapBackend(16, 5*time.Millisecond)
	be2 := newCapBackend(16, 5*time.Millisecond)
	be3 := newCapBackend(16, 5*time.Millisecond)
	defer be1.Close()
	defer be2.Close()
	defer be3.Close()

	mr := miniredis.RunT(t)
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 512,
		},
	}

	buildProxy := func(balancer, adaptiveAlg, redisAddr string) (*Runtime, *httptest.Server) {
		cfg := config.Config{
			Listen: config.ListenConfig{HTTP: "127.0.0.1:0", Admin: "127.0.0.1:0"},
			Upstreams: []config.UpstreamConfig{{
				Name: "core", Scheme: "http", Balancer: balancer,
				Backends: []string{be1.srv.URL, be2.srv.URL, be3.srv.URL},
				Breaker: config.BreakerConfig{
					MinRequests: 4, ConsecFailures: 3, OpenFor: 5 * time.Second, MaxOpenFor: 10 * time.Second,
				},
				Adaptive: config.AdaptiveConfig{
					Algorithm: adaptiveAlg, Initial: 32, Min: 4, Max: 64, Window: 50 * time.Millisecond, MinSamples: 5, Backoff: 0.7, FloorWindows: 4,
				},
			}},
			Routes: []config.RouteConfig{
				{Match: config.RouteMatch{PathPrefix: "/ping"}, Upstream: "core"},
				{Match: config.RouteMatch{PathPrefix: "/work"}, Upstream: "core", RateLimit: "api"},
				{Match: config.RouteMatch{PathPrefix: "/slow"}, Upstream: "core"},
			},
			RateLimit: config.RateLimitConfig{
				Redis: config.RedisConfig{Addr: redisAddr, Timeout: 20 * time.Millisecond, PoolSize: 32, Bulkhead: 128,
					Breaker: config.BreakerConfig{MinRequests: 3, ConsecFailures: 3, OpenFor: 5 * time.Second, MaxOpenFor: 10 * time.Second}},
				Fallback: config.FallbackConfig{Shards: 64, SlotsPerShard: 64, LimitDivisor: 1},
				Policies: []config.PolicyConfig{{
					Name: "api", Algorithm: "gcra", Rate: 300, Period: time.Second, Burst: 30,
					Key: config.KeySpec{By: "header", Name: "X-Api-Key"}, OnStoreFailure: "local_fallback",
				}},
			},
		}
		rt, err := BuildRuntime(cfg, clock.NewReal(), nil)
		if err != nil {
			t.Fatalf("BuildRuntime: %v", err)
		}
		srv := httptest.NewServer(rt.Handler)
		return rt, srv
	}

	var results []benchResult
	record := func(name string, res benchResult) {
		res.name = name
		results = append(results, res)
	}

	// B0: Direct to mockbackend (/ping)
	record("B0 (Direct mockbackend)", runOpenLoop(client, be1.srv.URL, 500, 1500*time.Millisecond, nil, func(_ int) string { return "/ping" }))

	// B1: Proxy passthrough (/ping)
	rt1, p1 := buildProxy("least_conn", "none", mr.Addr())
	record("B1 (Proxy passthrough)", runOpenLoop(client, p1.URL, 500, 1500*time.Millisecond, nil, func(_ int) string { return "/ping" }))
	p1.Close()
	if rt1.RedisCloser != nil {
		_ = rt1.RedisCloser.Close() // why: cleanup
	}

	// B2: P2C (least_conn) vs RoundRobin (/ping)
	rt2, p2 := buildProxy("round_robin", "none", mr.Addr())
	record("B2 (RoundRobin 3 backends)", runOpenLoop(client, p2.URL, 500, 1500*time.Millisecond, nil, func(_ int) string { return "/ping" }))
	p2.Close()
	if rt2.RedisCloser != nil {
		_ = rt2.RedisCloser.Close() // why: cleanup
	}

	// B3: Distributed GCRA (Redis healthy, 500 RPS offered > 300/s limit)
	rt3, p3 := buildProxy("least_conn", "none", mr.Addr())
	record("B3 (GCRA Redis healthy)", runOpenLoop(client, p3.URL, 500, 1500*time.Millisecond, func(_ int) string { return "shared-key" }, func(_ int) string { return "/work" }))
	p3.Close()
	if rt3.RedisCloser != nil {
		_ = rt3.RedisCloser.Close() // why: cleanup
	}

	// B4: Redis outage -> 64-shard local fallback
	rt4, p4 := buildProxy("least_conn", "none", "127.0.0.1:1")
	record("B4 (Redis outage -> local)", runOpenLoop(client, p4.URL, 500, 1500*time.Millisecond, func(_ int) string { return "shared-key" }, func(_ int) string { return "/work" }))
	p4.Close()
	if rt4.RedisCloser != nil {
		_ = rt4.RedisCloser.Close() // why: cleanup
	}

	// B5: 5x backend slowdown (25ms instead of 5ms) with Vegas+AIMD ON
	be1.serviceNs.Store(25 * time.Millisecond.Nanoseconds())
	be2.serviceNs.Store(25 * time.Millisecond.Nanoseconds())
	be3.serviceNs.Store(25 * time.Millisecond.Nanoseconds())
	rt5, p5 := buildProxy("least_conn", "vegas_aimd", "")
	ctx5, cancel5 := context.WithCancel(context.Background())
	rt5.StartLoops(ctx5)
	record("B5 (5x slowdown, Vegas ON)", runOpenLoop(client, p5.URL, 600, 1500*time.Millisecond, nil, func(_ int) string { return "/ping-miss-fallback" }))
	// Actually hit /ping? no, /ping has no capacity sleep; hit /slow-ish /work? Let's use /work without rate limit by using a unique key per req!
	cancel5()
	p5.Close()
	// Re-run B5 cleanly on /work with unique keys so adaptive is the only limiter!
	results = results[:len(results)-1]
	rt5b, p5b := buildProxy("least_conn", "vegas_aimd", "")
	ctx5b, cancel5b := context.WithCancel(context.Background())
	rt5b.StartLoops(ctx5b)
	record("B5 (5x slowdown, Vegas ON)", runOpenLoop(client, p5b.URL, 600, 1500*time.Millisecond, func(i int) string { return fmt.Sprintf("u-%d", i) }, func(_ int) string { return "/work" }))
	cancel5b()
	p5b.Close()

	// B6: Backend crash (be1 returns 500) -> Circuit Breaker isolates be1
	be1.serviceNs.Store(5 * time.Millisecond.Nanoseconds())
	be2.serviceNs.Store(5 * time.Millisecond.Nanoseconds())
	be3.serviceNs.Store(5 * time.Millisecond.Nanoseconds())
	be1.failAll.Store(true)
	rt6, p6 := buildProxy("least_conn", "none", "")
	record("B6 (1/3 backend crash -> CB)", runOpenLoop(client, p6.URL, 400, 1500*time.Millisecond, func(i int) string { return fmt.Sprintf("u-%d", i) }, func(_ int) string { return "/work" }))
	p6.Close()
	_ = rt6

	// B7: Graceful drain under active /slow traffic
	be1.failAll.Store(false)
	rt7, p7 := buildProxy("least_conn", "none", "")
	var wg7 sync.WaitGroup
	var res7 benchResult
	wg7.Add(1)
	go func() {
		defer wg7.Done()
		res7 = runOpenLoop(client, p7.URL, 200, 1000*time.Millisecond, nil, func(i int) string {
			if i%10 == 0 {
				return "/slow"
			}
			return "/ping"
		})
	}()
	time.Sleep(300 * time.Millisecond)
	p7.CloseClientConnections()
	wg7.Wait()
	p7.Close()
	record("B7 (Drain under /slow)", res7)
	_ = rt7

	fmt.Println("\n| Benchmark | Offered RPS | 2xx | Shed/429 | 2xx p50 | 2xx p99 |")
	fmt.Println("| :--- | :---: | :---: | :---: | :---: | :---: |")
	for _, r := range results {
		fmt.Printf("| %s | %d | %d | %d | %v | %v |\n", r.name, r.offeredRPS, r.okCount, r.shedCount, r.p50.Round(10*time.Microsecond), r.p99.Round(10*time.Microsecond))
	}
}
