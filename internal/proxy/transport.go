package proxy

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

// ErrUnsupportedScheme is returned when an upstream uses a scheme outside {http, https}.
var ErrUnsupportedScheme = errors.New("unsupported upstream scheme")

// NewTransport builds a pooled *http.Transport per ARCH §5:
//   - Only "http" and "https" schemes are allowed (no h2c in v1).
//   - DisableCompression: true (pass-through; never transparently decompress).
//   - MaxConnsPerHost: 0 (unset; concurrency is bounded by the adaptive limiter, not Transport).
//   - ForceAttemptHTTP2: true when scheme == "https".
//   - DialContext timeout, TLSHandshakeTimeout, ResponseHeaderTimeout, IdleConnTimeout, MaxIdleConnsPerHost from cfg.
func NewTransport(scheme string, cfg config.TransportConfig) (*http.Transport, error) {
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: %q (must be 'http' or 'https')", ErrUnsupportedScheme, scheme)
	}

	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 1 * time.Second
	}
	tlsTimeout := cfg.TLSHandshakeTimeout
	if tlsTimeout <= 0 {
		tlsTimeout = 2 * time.Second
	}
	hdrTimeout := cfg.ResponseHeaderTimeout
	if hdrTimeout <= 0 {
		hdrTimeout = 5 * time.Second
	}
	idleTimeout := cfg.IdleConnTimeout
	if idleTimeout <= 0 {
		idleTimeout = 30 * time.Second
	}
	maxIdle := cfg.MaxIdleConnsPerHost
	if maxIdle <= 0 {
		maxIdle = 512
	}

	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     scheme == "https",
		MaxIdleConns:          maxIdle,
		MaxIdleConnsPerHost:   maxIdle,
		MaxConnsPerHost:       0, // Never cap here; avoids hidden queuing inside http.Transport.
		IdleConnTimeout:       idleTimeout,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: hdrTimeout,
		DisableCompression:    true, // Pass-through: do not transparently decompress upstream responses.
	}, nil
}
