package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// AdminServer serves internal liveness, readiness, and metrics endpoints on a separate port.
type AdminServer struct {
	srv   *http.Server
	ln    net.Listener
	ready atomic.Bool
}

// NewAdminServer creates an AdminServer bound to addr. Readiness starts true.
// metricsHandler may be nil, in which case a placeholder 200 OK handler is mounted.
func NewAdminServer(addr string, metricsHandler http.Handler) (*AdminServer, error) {
	a := &AdminServer{}
	a.ready.Store(true)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.handleHealthz)
	mux.HandleFunc("GET /readyz", a.handleReadyz)
	if metricsHandler != nil {
		mux.Handle("GET /metrics", metricsHandler)
	} else {
		mux.HandleFunc("GET /metrics", a.handleMetricsPlaceholder)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen admin %q: %w", addr, err)
	}
	a.ln = ln
	a.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return a, nil
}

// Start begins serving admin requests in a background goroutine until Shutdown/Close.
func (a *AdminServer) Start() {
	go func() {
		if err := a.srv.Serve(a.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return
		}
	}()
}

// Addr returns the bound network address of the admin listener.
func (a *AdminServer) Addr() string {
	return a.ln.Addr().String()
}

// SetReady flips the /readyz status (200 when ready, 503 when draining).
func (a *AdminServer) SetReady(ready bool) {
	a.ready.Store(ready)
}

// Ready reports the current readiness state.
func (a *AdminServer) Ready() bool {
	return a.ready.Load()
}

// Shutdown gracefully stops the admin server.
func (a *AdminServer) Shutdown(ctx context.Context) error {
	if err := a.srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("admin server shutdown: %w", err)
	}
	return nil
}

func (a *AdminServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n")) // why: static liveness response
}

func (a *AdminServer) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if !a.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("draining\n")) // why: static draining response
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ready\n")) // why: static readiness response
}

func (a *AdminServer) handleMetricsPlaceholder(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("# metrics placeholder (wired in W3-04)\n")) // why: placeholder exposition
}
