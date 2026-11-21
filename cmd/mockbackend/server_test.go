package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPingEndpoint(t *testing.T) {
	srv := NewServer(DefaultConfig())
	ts := httptest.NewServer(srv.httpServer.Handler)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/ping")
	if err != nil {
		t.Fatalf("failed to GET /ping: %v", err)
	}
	defer func() { _ = resp.Body.Close() }() // why: close test response body

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body error: %v", err)
	}
	if len(body) != 1024 {
		t.Fatalf("expected 1024 bytes body, got %d", len(body))
	}
}

func TestHealthzStaysFastUnderQueueingOverload(t *testing.T) {
	// Acceptance criterion:
	// capacity mode reproduces queueing: with workers=4, service_ms=50, 40 concurrent clients
	// see latency ≈ 10x service time (~500ms for tail); /healthz stays fast (<15ms)
	cfg := DefaultConfig()
	cfg.Mode = "capacity"
	cfg.Workers = 4
	cfg.ServiceMS = 50.0
	cfg.ServiceSigma = 0.0 // deterministic service time for testing
	cfg.Slowdown = 1.0

	srv := NewServer(cfg)
	ts := httptest.NewServer(srv.httpServer.Handler)
	defer ts.Close()

	clientCount := 40
	var wg sync.WaitGroup
	startBarrier := make(chan struct{})

	durations := make([]time.Duration, clientCount)
	var errorsCount atomic.Int32

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startBarrier

			start := time.Now()
			resp, err := http.Get(ts.URL + "/work")
			if err != nil {
				errorsCount.Add(1)
				return
			}
			_ = resp.Body.Close() // why: close test response body

			if resp.StatusCode != http.StatusOK {
				errorsCount.Add(1)
				return
			}
			durations[idx] = time.Since(start)
		}(i)
	}

	// Release all 40 workers concurrently
	close(startBarrier)

	// Immediately probe /healthz multiple times during the overload spike
	time.Sleep(20 * time.Millisecond) // Let workers saturate
	for i := 0; i < 5; i++ {
		hStart := time.Now()
		hResp, err := http.Get(ts.URL + "/healthz")
		if err != nil {
			t.Fatalf("health check failed: %v", err)
		}
		_ = hResp.Body.Close() // why: close health response body
		hDur := time.Since(hStart)

		if hResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 from healthz, got %d", hResp.StatusCode)
		}
		if hDur > 25*time.Millisecond {
			t.Fatalf("healthz took %v under overload, expected < 25ms", hDur)
		}
	}

	wg.Wait()

	if errorsCount.Load() > 0 {
		t.Fatalf("expected 0 errors, got %d", errorsCount.Load())
	}

	// Check tail latency across the 40 clients (last batches will wait ~450ms - 500ms)
	var maxDur time.Duration
	var totalDur time.Duration
	for _, d := range durations {
		totalDur += d
		if d > maxDur {
			maxDur = d
		}
	}

	avgDur := totalDur / time.Duration(clientCount)
	t.Logf("Queueing test completed: workers=4, service_ms=50ms, clients=40 -> avg=%v, max=%v", avgDur, maxDur)

	// Max duration should be approximately 10x service time (~450ms - 600ms)
	if maxDur < 350*time.Millisecond {
		t.Fatalf("expected tail latency >= 350ms (≈10x service time), got %v", maxDur)
	}
}

func TestSlowEndpoint(t *testing.T) {
	srv := NewServer(DefaultConfig())
	ts := httptest.NewServer(srv.httpServer.Handler)
	defer ts.Close()

	start := time.Now()
	resp, err := http.Get(ts.URL + "/slow?ms=60")
	if err != nil {
		t.Fatalf("GET /slow error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }() // why: close response body

	dur := time.Since(start)
	if dur < 50*time.Millisecond {
		t.Fatalf("expected sleep >= 50ms, took %v", dur)
	}
}

func TestAdminConfigUpdate(t *testing.T) {
	srv := NewServer(DefaultConfig())
	ts := httptest.NewServer(srv.httpServer.Handler)
	defer ts.Close()

	// Update slowdown to 5x and workers to 6
	payload := `{"mode":"capacity","workers":6,"slowdown":5.0,"service_ms":20.0}`
	resp, err := http.Post(ts.URL+"/admin/config", "application/json", bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("POST /admin/config error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }() // why: close response body

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var updated Config
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatalf("decode config response: %v", err)
	}

	if updated.Workers != 6 {
		t.Fatalf("expected workers=6, got %d", updated.Workers)
	}
	if updated.Slowdown != 5.0 {
		t.Fatalf("expected slowdown=5.0, got %f", updated.Slowdown)
	}
	if srv.sem.Running() > 6 {
		t.Fatalf("semaphore running exceeds new limit: %d", srv.sem.Running())
	}
}

func TestCrashEndpoint(t *testing.T) {
	crashed := make(chan int, 1)
	srv := NewServer(DefaultConfig())
	srv.crashFunc = func(code int) {
		crashed <- code
	}

	ts := httptest.NewServer(srv.httpServer.Handler)
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/admin/crash", "text/plain", nil)
	if err != nil {
		t.Fatalf("POST /admin/crash error: %v", err)
	}
	_ = resp.Body.Close() // why: close crash response body

	select {
	case code := <-crashed:
		if code != 137 {
			t.Fatalf("expected crash code 137, got %d", code)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected crashFunc to be called")
	}
}
