package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

// writeTestCert generates a self-signed ECDSA cert with the given serial number into certPath/keyPath.
func writeTestCert(t *testing.T, certPath, keyPath string, serial int64) *x509.CertPool {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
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

func TestDualStackTLS_VersionsAndALPN(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "srv.crt")
	keyFile := filepath.Join(dir, "srv.key")
	pool := writeTestCert(t, certFile, keyFile, 1)

	cfg := config.Config{
		Listen: config.ListenConfig{HTTPS: ":0"},
		TLS:    config.TLSConfig{CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"},
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.Proto)) // why: echo negotiated protocol
	})

	ds, err := NewDataServer(context.Background(), cfg, handler)
	if err != nil {
		t.Fatalf("NewDataServer: %v", err)
	}
	ds.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ds.Shutdown(ctx) // why: test server cleanup
	}()

	addrs := ds.HTTPSAddrs()
	if len(addrs) != 2 {
		t.Fatalf("expected 2 dual-stack listeners (tcp4 + tcp6), got %d: %v", len(addrs), addrs)
	}
	_, port, err := net.SplitHostPort(addrs[0])
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}

	// Verify both IPv4 (127.0.0.1) and IPv6 ([::1]) over TLS 1.2, TLS 1.3, h1.1, and h2.
	targets := []struct {
		name string
		host string
	}{
		{name: "ipv4", host: "127.0.0.1"},
		{name: "ipv6", host: "[::1]"},
	}

	for _, tgt := range targets {
		baseURL := "https://" + net.JoinHostPort(strings.Trim(tgt.host, "[]"), port)

		t.Run(tgt.name+"/tls1.2_http1.1", func(t *testing.T) {
			client := &http.Client{
				Transport: &http.Transport{
					TLSClientConfig: &tls.Config{
						RootCAs:    pool,
						MinVersion: tls.VersionTLS12,
						MaxVersion: tls.VersionTLS12,
					},
				},
			}
			resp, err := client.Get(baseURL)
			if err != nil {
				t.Fatalf("GET %s (TLS 1.2): %v", baseURL, err)
			}
			_ = resp.Body.Close() // why: close test response body
			if resp.TLS.Version != tls.VersionTLS12 {
				t.Fatalf("expected TLS 1.2, got 0x%x", resp.TLS.Version)
			}
		})

		t.Run(tgt.name+"/tls1.3_h2", func(t *testing.T) {
			client := &http.Client{
				Transport: &http.Transport{
					ForceAttemptHTTP2: true,
					TLSClientConfig: &tls.Config{
						RootCAs:    pool,
						MinVersion: tls.VersionTLS13,
						MaxVersion: tls.VersionTLS13,
						NextProtos: []string{"h2", "http/1.1"},
					},
				},
			}
			resp, err := client.Get(baseURL)
			if err != nil {
				t.Fatalf("GET %s (TLS 1.3 h2): %v", baseURL, err)
			}
			_ = resp.Body.Close() // why: close test response body
			if resp.TLS.Version != tls.VersionTLS13 {
				t.Fatalf("expected TLS 1.3, got 0x%x", resp.TLS.Version)
			}
			if resp.Proto != "HTTP/2.0" || resp.TLS.NegotiatedProtocol != "h2" {
				t.Fatalf("expected HTTP/2.0 (ALPN h2), got proto=%s alpn=%s", resp.Proto, resp.TLS.NegotiatedProtocol)
			}
		})

		t.Run(tgt.name+"/tls1.1_rejected", func(t *testing.T) {
			client := &http.Client{
				Transport: &http.Transport{
					TLSClientConfig: &tls.Config{
						RootCAs:    pool,
						MinVersion: tls.VersionTLS11, //nolint:staticcheck // intentionally testing TLS 1.1 rejection
						MaxVersion: tls.VersionTLS11, //nolint:staticcheck // intentionally testing TLS 1.1 rejection
					},
				},
			}
			resp, err := client.Get(baseURL)
			if err == nil {
				_ = resp.Body.Close() // why: close unexpected response body
				t.Fatal("expected TLS 1.1 connection to be rejected, but it succeeded")
			}
		})
	}
}

func TestCertHotReloadWithoutDroppingActiveConn(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "srv.crt")
	keyFile := filepath.Join(dir, "srv.key")
	poolA := writeTestCert(t, certFile, keyFile, 101)

	cfg := config.Config{
		Listen: config.ListenConfig{HTTPS: "127.0.0.1:0"},
		TLS:    config.TLSConfig{CertFile: certFile, KeyFile: keyFile, MinVersion: "1.2"},
	}

	inHandler := make(chan struct{})
	releaseHandler := make(chan struct{})

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case inHandler <- struct{}{}:
		default:
		}
		<-releaseHandler
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok")) // why: test response write
	})

	ds, err := NewDataServer(context.Background(), cfg, handler)
	if err != nil {
		t.Fatalf("NewDataServer: %v", err)
	}
	ds.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ds.Shutdown(ctx) // why: test server cleanup
	}()

	url := "https://" + ds.HTTPSAddrs()[0]

	// 1. Start an active request using cert A (serial 101) and pause inside handler.
	activeDone := make(chan error, 1)
	go func() {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: poolA}}}
		resp, reqErr := c.Get(url)
		if reqErr != nil {
			activeDone <- reqErr
			return
		}
		defer func() { _ = resp.Body.Close() }() // why: close test response body
		_, _ = io.ReadAll(resp.Body)             // why: drain body
		activeDone <- nil
	}()

	<-inHandler

	// 2. Replace cert on disk with cert B (serial 202) and hot-reload while request is in-flight.
	poolB := writeTestCert(t, certFile, keyFile, 202)
	if err := ds.ReloadCert(); err != nil {
		t.Fatalf("ReloadCert: %v", err)
	}

	// 3. Release active connection and verify it completes cleanly without dropping.
	close(releaseHandler)
	if err := <-activeDone; err != nil {
		t.Fatalf("active connection dropped during cert reload: %v", err)
	}

	// 4. Verify a new connection receives cert B (serial 202).
	cNew := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: poolB}}}
	resp, err := cNew.Get(url)
	if err != nil {
		t.Fatalf("new connection after reload failed: %v", err)
	}
	_ = resp.Body.Close() // why: close test response body

	gotSerial := resp.TLS.PeerCertificates[0].SerialNumber.Int64()
	if gotSerial != 202 {
		t.Fatalf("expected reloaded cert serial 202, got %d", gotSerial)
	}
}

func TestAdminServer(t *testing.T) {
	adm, err := NewAdminServer("127.0.0.1:0", nil)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	adm.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = adm.Shutdown(ctx) // why: admin server cleanup
	}()

	base := "http://" + adm.Addr()

	// /healthz -> 200
	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close() // why: close test response body
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /healthz, got %d", resp.StatusCode)
	}

	// /readyz -> 200, then 503 when SetReady(false)
	resp, err = http.Get(base + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = resp.Body.Close() // why: close test response body
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /readyz, got %d", resp.StatusCode)
	}

	adm.SetReady(false)
	resp, err = http.Get(base + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz while draining: %v", err)
	}
	_ = resp.Body.Close() // why: close test response body
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from /readyz when draining, got %d", resp.StatusCode)
	}

	// /metrics -> 200
	resp, err = http.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	_ = resp.Body.Close() // why: close test response body
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /metrics, got %d", resp.StatusCode)
	}
}
