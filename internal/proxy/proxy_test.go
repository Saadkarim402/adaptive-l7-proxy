package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func makeSnapshotPtr(t *testing.T, backendURL string, trCfg config.TransportConfig) *atomic.Pointer[config.Snapshot] {
	t.Helper()
	cfg := &config.Config{
		Listen: config.ListenConfig{HTTP: ":8080"},
		Upstreams: []config.UpstreamConfig{
			{
				Name:      "api",
				Scheme:    "http",
				Balancer:  "round_robin",
				Backends:  []string{backendURL},
				Transport: trCfg,
				Adaptive:  config.AdaptiveConfig{Algorithm: "none"},
			},
		},
		Routes: []config.RouteConfig{
			{Match: config.RouteMatch{PathPrefix: "/api/"}, Upstream: "api"},
		},
	}
	snap, err := config.Compile(cfg)
	if err != nil {
		t.Fatalf("compile config: %v", err)
	}
	var ptr atomic.Pointer[config.Snapshot]
	ptr.Store(snap)
	return &ptr
}

func TestNewTransport(t *testing.T) {
	cfg := config.TransportConfig{
		DialTimeout:           1 * time.Second,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   128,
	}

	t.Run("http", func(t *testing.T) {
		tr, err := NewTransport("http", cfg)
		if err != nil {
			t.Fatalf("NewTransport(http): %v", err)
		}
		if !tr.DisableCompression {
			t.Fatal("expected DisableCompression=true")
		}
		if tr.MaxConnsPerHost != 0 {
			t.Fatalf("expected MaxConnsPerHost=0 (no hidden queue), got %d", tr.MaxConnsPerHost)
		}
		if tr.ResponseHeaderTimeout != 5*time.Second {
			t.Fatalf("expected ResponseHeaderTimeout=5s, got %v", tr.ResponseHeaderTimeout)
		}
	})

	t.Run("https", func(t *testing.T) {
		tr, err := NewTransport("https", cfg)
		if err != nil {
			t.Fatalf("NewTransport(https): %v", err)
		}
		if !tr.ForceAttemptHTTP2 {
			t.Fatal("expected ForceAttemptHTTP2=true for https")
		}
	})

	t.Run("h2c_rejected", func(t *testing.T) {
		_, err := NewTransport("h2c", cfg)
		if !errors.Is(err, ErrUnsupportedScheme) {
			t.Fatalf("expected ErrUnsupportedScheme for h2c, got %v", err)
		}
	})
}

func TestFlightReleaseOnce(t *testing.T) {
	var count atomic.Int32
	f := NewFlight(func() {
		count.Add(1)
	})

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.Release()
		}()
	}
	wg.Wait()

	if got := count.Load(); got != 1 {
		t.Fatalf("expected onRelease to be called exactly once, got %d", got)
	}
}

func TestMapError(t *testing.T) {
	if got := MapError(context.Canceled); got != ClientClosedStatus {
		t.Fatalf("expected 499 for context.Canceled, got %d", got)
	}
	if got := MapError(context.DeadlineExceeded); got != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 for DeadlineExceeded, got %d", got)
	}
	if got := MapError(&net.OpError{Op: "dial", Err: errors.New("connection refused")}); got != http.StatusBadGateway {
		t.Fatalf("expected 502 for dial error, got %d", got)
	}
}

func TestHandler_RouteMatchAnd404(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "ok:%s", r.URL.Path) // why: test backend response
	}))
	defer backend.Close()

	h, err := NewHandler(makeSnapshotPtr(t, backend.URL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	resp, err := http.Get(proxySrv.URL + "/api/hello")
	if err != nil {
		t.Fatalf("GET /api/hello: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close() // why: close test response body
	if resp.StatusCode != http.StatusOK || string(body) != "ok:/api/hello" {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
	}

	resp404, err := http.Get(proxySrv.URL + "/unknown")
	if err != nil {
		t.Fatalf("GET /unknown: %v", err)
	}
	_ = resp404.Body.Close() // why: close test response body
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unmatched route, got %d", resp404.StatusCode)
	}
}

func TestHandler_StreamingPassthrough(t *testing.T) {
	chunk2Gate := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected http.Flusher")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("chunk1\n")) // why: test streaming chunk 1
		flusher.Flush()

		<-chunk2Gate
		_, _ = w.Write([]byte("chunk2\n")) // why: test streaming chunk 2
		flusher.Flush()
	}))
	defer backend.Close()

	h, err := NewHandler(makeSnapshotPtr(t, backend.URL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	resp, err := http.Get(proxySrv.URL + "/api/stream")
	if err != nil {
		t.Fatalf("GET /api/stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }() // why: close test response body

	reader := bufio.NewReader(resp.Body)
	line1, err := reader.ReadString('\n')
	if err != nil || line1 != "chunk1\n" {
		t.Fatalf("expected chunk1 immediately without buffering, got %q err=%v", line1, err)
	}

	// Only release chunk2 AFTER chunk1 was already received by client!
	close(chunk2Gate)
	line2, err := reader.ReadString('\n')
	if err != nil || line2 != "chunk2\n" {
		t.Fatalf("expected chunk2, got %q err=%v", line2, err)
	}
}

func TestHandler_ClientCancelMidStreamReleasesOnce(t *testing.T) {
	var activeFlights atomic.Int64
	var releaseCalls atomic.Int64

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("start\n")) // why: test stream start
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer backend.Close()

	h, err := NewHandler(
		makeSnapshotPtr(t, backend.URL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}),
		WithFlightHook(func() func() {
			activeFlights.Add(1)
			return func() {
				activeFlights.Add(-1)
				releaseCalls.Add(1)
			}
		}),
	)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxySrv.URL+"/api/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	buf := make([]byte, 6)
	_, _ = io.ReadFull(resp.Body, buf) // why: read first chunk before cancelling
	cancel()
	_ = resp.Body.Close() // why: close cancelled response body

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if activeFlights.Load() == 0 && releaseCalls.Load() == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected activeFlights=0 and releaseCalls=1, got active=%d releases=%d", activeFlights.Load(), releaseCalls.Load())
}

func TestHandler_ErrorMapping502And504(t *testing.T) {
	// 1. 502 Bad Gateway on closed backend port
	closedSrv := httptest.NewServer(http.NewServeMux())
	closedURL := closedSrv.URL
	closedSrv.Close()

	h502, err := NewHandler(makeSnapshotPtr(t, closedURL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}))
	if err != nil {
		t.Fatalf("NewHandler(502): %v", err)
	}
	p502 := httptest.NewServer(h502)
	defer p502.Close()

	resp502, err := http.Get(p502.URL + "/api/fail")
	if err != nil {
		t.Fatalf("GET 502: %v", err)
	}
	_ = resp502.Body.Close() // why: close test response body
	if resp502.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 Bad Gateway, got %d", resp502.StatusCode)
	}

	// 2. 504 Gateway Timeout when backend exceeds ResponseHeaderTimeout
	hangGate := make(chan struct{})
	defer close(hangGate)
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hangGate:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hangSrv.Close()

	h504, err := NewHandler(makeSnapshotPtr(t, hangSrv.URL, config.TransportConfig{
		ResponseHeaderTimeout: 50 * time.Millisecond,
		IdleConnTimeout:       30 * time.Second,
	}))
	if err != nil {
		t.Fatalf("NewHandler(504): %v", err)
	}
	p504 := httptest.NewServer(h504)
	defer p504.Close()

	resp504, err := http.Get(p504.URL + "/api/slow")
	if err != nil {
		t.Fatalf("GET 504: %v", err)
	}
	_ = resp504.Body.Close() // why: close test response body
	if resp504.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 Gateway Timeout, got %d", resp504.StatusCode)
	}
}

func TestHandler_TrailersPreserved(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Checksum")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("payload")) // why: test trailer body
		w.Header().Set("X-Checksum", "abc123")
	}))
	defer backend.Close()

	h, err := NewHandler(makeSnapshotPtr(t, backend.URL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	resp, err := http.Get(proxySrv.URL + "/api/trailers")
	if err != nil {
		t.Fatalf("GET /api/trailers: %v", err)
	}
	_, _ = io.ReadAll(resp.Body) // why: trailers are populated only after body EOF
	_ = resp.Body.Close()        // why: close test response body

	if got := resp.Trailer.Get("X-Checksum"); got != "abc123" {
		t.Fatalf("expected trailer X-Checksum=abc123, got %q", got)
	}
}

func TestHandler_BodySizeLimitAndXFF(t *testing.T) {
	var gotXFF string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotXFF = r.Header.Get("X-Forwarded-For")
		_, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	h, err := NewHandler(
		makeSnapshotPtr(t, backend.URL, config.TransportConfig{IdleConnTimeout: 30 * time.Second}),
		WithMaxBodyBytes(16),
	)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	// 1. Small body succeeds and forwards X-Forwarded-For
	reqOK, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/api/upload", strings.NewReader("hello"))
	reqOK.Header.Set("X-Forwarded-For", "1.2.3.4")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("POST small: %v", err)
	}
	_ = respOK.Body.Close() // why: close test response body
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for small body, got %d", respOK.StatusCode)
	}
	if !strings.HasPrefix(gotXFF, "1.2.3.4, ") {
		t.Fatalf("expected XFF to preserve 1.2.3.4 and append client IP, got %q", gotXFF)
	}

	// 2. Oversized body (> 16 bytes) is rejected
	bigBody := bytes.Repeat([]byte("x"), 1024)
	respBig, err := http.Post(proxySrv.URL+"/api/upload", "text/plain", bytes.NewReader(bigBody))
	if err == nil {
		_ = respBig.Body.Close() // why: close test response body
		if respBig.StatusCode == http.StatusOK {
			t.Fatal("expected oversized body (> 16 bytes) to be rejected, but got 200 OK")
		}
	}
}
