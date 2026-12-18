package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

// DefaultMaxBodyBytes is the default per-request body limit (10 MiB per ARCH §4).
const DefaultMaxBodyBytes int64 = 10 << 20

// ErrNilConfig is returned when NewHandler receives a nil or uninitialized Snapshot pointer.
var ErrNilConfig = errors.New("proxy config snapshot cannot be nil")

// Handler orchestrates the proxy request pipeline (S3 route match -> S7 forward).
type Handler struct {
	cfg          *atomic.Pointer[config.Snapshot]
	proxies      map[string]*httputil.ReverseProxy
	maxBodyBytes int64
	flightHook   func() func() // optional test/telemetry hook: called at start, returns release fn
}

// Option configures optional Handler settings.
type Option func(*Handler)

// WithMaxBodyBytes overrides DefaultMaxBodyBytes.
func WithMaxBodyBytes(n int64) Option {
	return func(h *Handler) {
		h.maxBodyBytes = n
	}
}

// WithFlightHook registers a hook called when a request enters S7; its returned func runs on release.
func WithFlightHook(hook func() func()) Option {
	return func(h *Handler) {
		h.flightHook = hook
	}
}

// NewHandler builds a v0 proxy Handler from an atomic config Snapshot pointer.
// It initializes one ReverseProxy + pooled Transport per backend URL in the initial snapshot.
func NewHandler(cfg *atomic.Pointer[config.Snapshot], opts ...Option) (*Handler, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}
	snap := cfg.Load()
	if snap == nil {
		return nil, ErrNilConfig
	}

	h := &Handler{
		cfg:          cfg,
		proxies:      make(map[string]*httputil.ReverseProxy),
		maxBodyBytes: DefaultMaxBodyBytes,
	}
	for _, opt := range opts {
		opt(h)
	}

	for _, u := range snap.Upstreams {
		tr, err := NewTransport(u.Scheme, u.Transport)
		if err != nil {
			return nil, fmt.Errorf("upstream %q transport: %w", u.Name, err)
		}
		for _, rawURL := range u.Backends {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return nil, fmt.Errorf("upstream %q backend %q: %w", u.Name, rawURL, err)
			}
			h.proxies[rawURL] = NewBackendProxy(parsed, tr, u.Transport.RequestTimeout)
		}
	}

	return h, nil
}

// ServeHTTP executes S3 (route match), enforces maxBodyBytes, attaches a Flight + TrackedBody,
// and forwards to the backend ReverseProxy.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	snap := h.cfg.Load()
	if snap == nil {
		http.Error(w, "proxy not configured", http.StatusServiceUnavailable)
		return
	}

	route := snap.Match(r)
	if route == nil {
		http.NotFound(w, r)
		return
	}

	if h.maxBodyBytes > 0 && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	}

	var releaseFn func()
	if h.flightHook != nil {
		releaseFn = h.flightHook()
	}
	h.Forward(w, r, route.Upstream.Backends[0], route.Upstream.Transport.RequestTimeout, releaseFn)
}

// Forward enforces maxBodyBytes, attaches a Flight + TrackedBody calling onRelease once,
// and forwards the request to backendURL.
func (h *Handler) Forward(w http.ResponseWriter, r *http.Request, backendURL string, reqTimeout time.Duration, onRelease func()) {
	rp, ok := h.proxies[backendURL]
	if !ok {
		if onRelease != nil {
			onRelease()
		}
		http.Error(w, "no backend proxy", http.StatusBadGateway)
		return
	}

	f := NewFlight(onRelease)
	defer f.Release()

	ctx := withFlight(r.Context(), f)
	if reqTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, reqTimeout)
		defer cancel()
	}

	rp.ServeHTTP(w, r.WithContext(ctx))
}
