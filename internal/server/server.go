package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
)

const defaultMaxHeaderBytes = 64 << 10 // 64 KiB (ARCH §4)

// DataServer manages the data-plane HTTP and HTTPS servers over dual-stack listeners.
type DataServer struct {
	httpsSrv *http.Server
	httpSrv  *http.Server
	httpsLns []net.Listener
	httpLns  []net.Listener
	reloader *CertReloader
	wg       sync.WaitGroup
}

// NewDataServer constructs the HTTPS and/or HTTP data-plane servers with ARCH §5 timeouts.
func NewDataServer(ctx context.Context, cfg config.Config, handler http.Handler) (*DataServer, error) {
	ds := &DataServer{}
	timeouts := applyDefaultTimeouts(cfg.Timeouts)

	if cfg.Listen.HTTPS != "" {
		reloader, err := NewCertReloader(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			return nil, err
		}
		tlsCfg, err := NewTLSConfig(cfg.TLS.MinVersion, reloader)
		if err != nil {
			return nil, err
		}
		lns, err := listenDualStack(ctx, cfg.Listen.HTTPS)
		if err != nil {
			return nil, err
		}
		ds.reloader = reloader
		ds.httpsLns = lns
		ds.httpsSrv = newHTTPServer(handler, timeouts, tlsCfg)
	}

	if cfg.Listen.HTTP != "" {
		lns, err := listenDualStack(ctx, cfg.Listen.HTTP)
		if err != nil {
			ds.closeListeners(ds.httpsLns)
			return nil, err
		}
		ds.httpLns = lns
		ds.httpSrv = newHTTPServer(handler, timeouts, nil)
	}

	return ds, nil
}

// Start launches accept loops for every configured listener.
func (d *DataServer) Start() {
	for _, ln := range d.httpsLns {
		wrapped := tls.NewListener(ln, d.httpsSrv.TLSConfig)
		d.serveListener(d.httpsSrv, wrapped)
	}
	for _, ln := range d.httpLns {
		d.serveListener(d.httpSrv, ln)
	}
}

// HTTPSAddrs returns the bound addresses of the HTTPS listeners (useful for ephemeral :0 tests).
func (d *DataServer) HTTPSAddrs() []string {
	return listenerAddrs(d.httpsLns)
}

// HTTPAddrs returns the bound addresses of the plaintext HTTP listeners.
func (d *DataServer) HTTPAddrs() []string {
	return listenerAddrs(d.httpLns)
}

// ReloadCert atomically reloads the TLS certificate from disk without dropping connections.
func (d *DataServer) ReloadCert() error {
	if d.reloader == nil {
		return ErrNoCertificate
	}
	return d.reloader.Reload()
}

// Shutdown gracefully drains active HTTP/HTTPS connections up to ctx's deadline.
func (d *DataServer) Shutdown(ctx context.Context) error {
	var firstErr error
	if d.httpsSrv != nil {
		if err := d.httpsSrv.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("https shutdown: %w", err)
		}
	}
	if d.httpSrv != nil {
		if err := d.httpSrv.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("http shutdown: %w", err)
		}
	}
	d.wg.Wait()
	return firstErr
}

// Close immediately closes all data-plane servers and listeners.
func (d *DataServer) Close() error {
	var firstErr error
	if d.httpsSrv != nil {
		if err := d.httpsSrv.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("https close: %w", err)
		}
	}
	if d.httpSrv != nil {
		if err := d.httpSrv.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("http close: %w", err)
		}
	}
	d.wg.Wait()
	return firstErr
}

func (d *DataServer) serveListener(srv *http.Server, ln net.Listener) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return
		}
	}()
}

func (d *DataServer) closeListeners(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close() // why: rollback already-opened listeners on partial startup failure
	}
}

func newHTTPServer(h http.Handler, t config.TimeoutsConfig, tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Handler:           h,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: t.ReadHeader,
		ReadTimeout:       t.Read,
		WriteTimeout:      t.Write,
		IdleTimeout:       t.Idle,
		MaxHeaderBytes:    defaultMaxHeaderBytes,
	}
}

func applyDefaultTimeouts(t config.TimeoutsConfig) config.TimeoutsConfig {
	if t.ReadHeader <= 0 {
		t.ReadHeader = 5 * time.Second
	}
	if t.Read <= 0 {
		t.Read = 30 * time.Second
	}
	if t.Write <= 0 {
		t.Write = 30 * time.Second
	}
	if t.Idle <= 0 {
		t.Idle = 120 * time.Second
	}
	return t
}

func listenerAddrs(lns []net.Listener) []string {
	addrs := make([]string, 0, len(lns))
	for _, ln := range lns {
		addrs = append(addrs, ln.Addr().String())
	}
	return addrs
}
