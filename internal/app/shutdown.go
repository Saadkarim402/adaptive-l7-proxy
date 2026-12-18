package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrImmediateExit is returned when a second termination signal arrives during drain.
var ErrImmediateExit = errors.New("second signal received: immediate exit")

// ReadinessAdmin controls the /readyz endpoint and shuts down the admin server.
type ReadinessAdmin interface {
	SetReady(ready bool)
	Shutdown(ctx context.Context) error
}

// DataDrainer abstracts the data-plane HTTP/HTTPS server lifecycle.
type DataDrainer interface {
	Shutdown(ctx context.Context) error
	Close() error
}

// Flusher abstracts components that flush buffered telemetry (e.g., OTel TracerProvider).
type Flusher interface {
	Shutdown(ctx context.Context) error
}

// Closer abstracts stateful clients closed at the end of shutdown (e.g., Redis).
type Closer interface {
	Close() error
}

// ShutdownConfig holds drain timings and lifecycle hooks.
type ShutdownConfig struct {
	PreStop      time.Duration
	DrainTimeout time.Duration
	FlushTimeout time.Duration
	OnForced     func()
	OnStep       func(step string)
}

// ShutdownDeps bundles the components orchestrated during graceful shutdown.
type ShutdownDeps struct {
	Admin       ReadinessAdmin
	Data        DataDrainer
	CancelLoops context.CancelFunc
	Tracer      Flusher
	Store       Closer
}

// Drain executes the graceful shutdown state machine (ARCH §7):
//  1. Flip /readyz -> 503 immediately while continuing to serve normally.
//  2. Wait PreStop for edge LB deregistration (aborts immediately on 2nd signal).
//  3. Server.Shutdown(DrainTimeout) -> closes listeners, sends Connection: close / h2 GOAWAY.
//     If DrainTimeout expires, force-closes via Server.Close() and calls OnForced.
//  4. Cancel background loops (health checkers, adaptive control loops).
//  5. Flush TracerProvider (FlushTimeout) -> Close Redis -> Shutdown admin server.
func Drain(cfg ShutdownConfig, deps ShutdownDeps, sigCh <-chan os.Signal) error {
	applyShutdownDefaults(&cfg)
	step := func(name string) {
		if cfg.OnStep != nil {
			cfg.OnStep(name)
		}
	}

	if deps.Admin != nil {
		deps.Admin.SetReady(false)
	}
	step("readiness_off")

	if err := waitPreStop(cfg.PreStop, sigCh); err != nil {
		return err
	}
	step("pre_stop_done")

	if err := drainDataServer(cfg, deps.Data, sigCh, step); err != nil {
		return err
	}

	if deps.CancelLoops != nil {
		deps.CancelLoops()
	}
	step("loops_stopped")

	if deps.Tracer != nil {
		fctx, fcancel := context.WithTimeout(context.Background(), cfg.FlushTimeout)
		_ = deps.Tracer.Shutdown(fctx) // why: best-effort trace flush within shutdown budget
		fcancel()
	}
	step("tracer_flushed")

	if deps.Store != nil {
		_ = deps.Store.Close() // why: final resource cleanup on process exit
	}
	step("store_closed")

	if deps.Admin != nil {
		actx, acancel := context.WithTimeout(context.Background(), cfg.FlushTimeout)
		_ = deps.Admin.Shutdown(actx) // why: best-effort admin server stop on exit
		acancel()
	}
	step("admin_shutdown")

	return nil
}

func applyShutdownDefaults(cfg *ShutdownConfig) {
	if cfg.PreStop < 0 {
		cfg.PreStop = 0
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = 30 * time.Second
	}
	if cfg.FlushTimeout <= 0 {
		cfg.FlushTimeout = 5 * time.Second
	}
}

func waitPreStop(d time.Duration, sigCh <-chan os.Signal) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-sigCh:
		return ErrImmediateExit
	}
}

func drainDataServer(cfg ShutdownConfig, data DataDrainer, sigCh <-chan os.Signal, step func(string)) error {
	if data == nil {
		return nil
	}
	step("server_shutdown")

	dctx, dcancel := context.WithTimeout(context.Background(), cfg.DrainTimeout)
	defer dcancel()

	done := make(chan error, 1)
	go func() {
		done <- data.Shutdown(dctx)
	}()

	select {
	case err := <-done:
		if err != nil {
			_ = data.Close() // why: force-close remaining connections after drain timeout
			if cfg.OnForced != nil {
				cfg.OnForced()
			}
			step("server_forced_close")
		}
		return nil
	case <-sigCh:
		_ = data.Close() // why: immediate exit requested by second signal
		return fmt.Errorf("%w: during server drain", ErrImmediateExit)
	}
}
