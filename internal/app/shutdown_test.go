package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/server"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func writeTestCert(t *testing.T, certPath, keyPath string) *x509.CertPool {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	return pool
}

type mockFlusher struct {
	onShutdown func()
}

func (m *mockFlusher) Shutdown(_ context.Context) error {
	if m.onShutdown != nil {
		m.onShutdown()
	}
	return nil
}

type mockCloser struct {
	onClose func()
}

func (m *mockCloser) Close() error {
	if m.onClose != nil {
		m.onClose()
	}
	return nil
}

func TestGracefulDrain_HTTP1AndHTTP2(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "srv.crt")
	keyFile := filepath.Join(dir, "srv.key")
	pool := writeTestCert(t, certFile, keyFile)

	adm, err := server.NewAdminServer("127.0.0.1:0", nil)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	adm.Start()

	var started atomic.Int32
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("drained-ok")) // why: test response write
		case <-r.Context().Done():
		}
	})

	ds, err := server.NewDataServer(context.Background(), config.Config{
		Listen: config.ListenConfig{HTTPS: "127.0.0.1:0"},
		TLS:    config.TLSConfig{CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"},
	}, handler)
	if err != nil {
		t.Fatalf("NewDataServer: %v", err)
	}
	ds.Start()

	baseURL := "https://" + ds.HTTPSAddrs()[0]

	h1Client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}
	h2Client := &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: pool, NextProtos: []string{"h2"}},
		},
	}

	var wg sync.WaitGroup
	var h1Resp, h2Resp *http.Response
	var h1Err, h2Err error

	wg.Add(2)
	go func() {
		defer wg.Done()
		h1Resp, h1Err = h1Client.Get(baseURL + "/slow")
	}()
	go func() {
		defer wg.Done()
		h2Resp, h2Err = h2Client.Get(baseURL + "/slow")
	}()

	// Wait until both in-flight requests have entered the handler.
	deadline := time.Now().Add(2 * time.Second)
	for started.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if started.Load() < 2 {
		t.Fatalf("expected 2 in-flight requests, got %d", started.Load())
	}

	var forced atomic.Int32
	var steps []string
	var stepsMu sync.Mutex
	drainDone := make(chan error, 1)

	loopsCtx, cancelLoops := context.WithCancel(context.Background())
	defer cancelLoops()

	go func() {
		drainDone <- Drain(
			ShutdownConfig{
				PreStop:      40 * time.Millisecond,
				DrainTimeout: 2 * time.Second,
				FlushTimeout: 1 * time.Second,
				OnForced:     func() { forced.Add(1) },
				OnStep: func(s string) {
					stepsMu.Lock()
					steps = append(steps, s)
					stepsMu.Unlock()
				},
			},
			ShutdownDeps{
				Admin:       adm,
				Data:        ds,
				CancelLoops: cancelLoops,
				Tracer:      &mockFlusher{},
				Store:       &mockCloser{},
			},
			make(chan os.Signal, 1),
		)
	}()

	// Immediately verify /readyz returns 503 during pre_stop.
	rResp, err := http.Get("http://" + adm.Addr() + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = rResp.Body.Close() // why: close test response body
	if rResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected /readyz 503 during drain, got %d", rResp.StatusCode)
	}

	// Wait until server_shutdown has started, then give net/http a moment to enter inShutdown.
	for time.Now().Before(deadline) {
		stepsMu.Lock()
		hasShutdown := len(steps) >= 3
		stepsMu.Unlock()
		if hasShutdown {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	close(release)

	wg.Wait()
	if err := <-drainDone; err != nil {
		t.Fatalf("Drain returned error: %v", err)
	}

	if h1Err != nil || h1Resp.StatusCode != http.StatusOK {
		t.Fatalf("h1 in-flight failed: resp=%v err=%v", h1Resp, h1Err)
	}
	body1, _ := io.ReadAll(h1Resp.Body)
	_ = h1Resp.Body.Close() // why: close test response body
	if string(body1) != "drained-ok" {
		t.Fatalf("unexpected h1 body: %q", string(body1))
	}
	if !h1Resp.Close {
		t.Fatalf("expected Connection: close (resp.Close=true) on h1 response during drain, got Close=%v Header=%q", h1Resp.Close, h1Resp.Header.Get("Connection"))
	}

	if h2Err != nil || h2Resp.StatusCode != http.StatusOK || h2Resp.Proto != "HTTP/2.0" {
		t.Fatalf("h2 in-flight failed: resp=%v err=%v", h2Resp, h2Err)
	}
	body2, _ := io.ReadAll(h2Resp.Body)
	_ = h2Resp.Body.Close() // why: close test response body
	if string(body2) != "drained-ok" {
		t.Fatalf("unexpected h2 body: %q", string(body2))
	}

	if forced.Load() != 0 {
		t.Fatalf("expected forced=0, got %d", forced.Load())
	}
	if loopsCtx.Err() == nil {
		t.Fatal("expected background loops context to be cancelled")
	}
	h1Client.CloseIdleConnections()
	h2Client.CloseIdleConnections()
}

func TestGracefulDrain_ForcedTimeoutAndOrdering(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "srv.crt")
	keyFile := filepath.Join(dir, "srv.key")
	pool := writeTestCert(t, certFile, keyFile)

	adm, err := server.NewAdminServer("127.0.0.1:0", nil)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	adm.Start()

	inHandler := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inHandler)
		<-r.Context().Done()
	})

	ds, err := server.NewDataServer(context.Background(), config.Config{
		Listen: config.ListenConfig{HTTP: "127.0.0.1:0"},
	}, handler)
	if err != nil {
		t.Fatalf("NewDataServer: %v", err)
	}
	ds.Start()
	_ = pool

	client := &http.Client{}
	go func() {
		resp, reqErr := client.Get("http://" + ds.HTTPAddrs()[0] + "/hang")
		if reqErr == nil {
			_ = resp.Body.Close() // why: close test response body
		}
	}()
	<-inHandler

	var forced atomic.Int32
	var steps []string
	_, cancelLoops := context.WithCancel(context.Background())

	err = Drain(
		ShutdownConfig{
			PreStop:      10 * time.Millisecond,
			DrainTimeout: 40 * time.Millisecond,
			FlushTimeout: 500 * time.Millisecond,
			OnForced:     func() { forced.Add(1) },
			OnStep:       func(s string) { steps = append(steps, s) },
		},
		ShutdownDeps{
			Admin:       adm,
			Data:        ds,
			CancelLoops: cancelLoops,
			Tracer:      &mockFlusher{},
			Store:       &mockCloser{},
		},
		make(chan os.Signal, 1),
	)
	if err != nil {
		t.Fatalf("Drain returned unexpected error: %v", err)
	}
	if forced.Load() != 1 {
		t.Fatalf("expected forced=1 on drain timeout, got %d", forced.Load())
	}

	wantOrder := []string{
		"readiness_off",
		"pre_stop_done",
		"server_shutdown",
		"server_forced_close",
		"loops_stopped",
		"tracer_flushed",
		"store_closed",
		"admin_shutdown",
	}
	if !reflect.DeepEqual(steps, wantOrder) {
		t.Fatalf("unexpected shutdown step order:\ngot:  %v\nwant: %v", steps, wantOrder)
	}
	client.CloseIdleConnections()
}

func TestGracefulDrain_SecondSignalImmediateExit(t *testing.T) {
	sigCh := make(chan os.Signal, 1)
	sigCh <- syscall.SIGTERM

	start := time.Now()
	err := Drain(
		ShutdownConfig{
			PreStop:      5 * time.Second,
			DrainTimeout: 5 * time.Second,
		},
		ShutdownDeps{},
		sigCh,
	)
	if !errors.Is(err, ErrImmediateExit) {
		t.Fatalf("expected ErrImmediateExit, got %v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("second signal took too long to abort: %v", time.Since(start))
	}
}
