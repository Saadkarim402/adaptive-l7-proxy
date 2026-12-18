package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/app"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/clock"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/config"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/server"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/telemetry"
)

func main() {
	cfgPath := flag.String("config", "configs/proxy.example.yaml", "path to proxy YAML configuration")
	flag.Parse()

	if err := run(*cfgPath); err != nil {
		fmt.Fprintf(os.Stderr, "proxy error: %v\n", err)
		os.Exit(1)
	}
}

func run(cfgPath string) error {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("read config %q: %w", cfgPath, err)
	}
	cfg, err := config.Parse(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("parse config: %w", err)
	}

	ctx, cancelLoops := context.WithCancel(context.Background())
	defer cancelLoops()

	tp, err := telemetry.InitTracer(ctx, telemetry.TracingConfig{
		Endpoint:    cfg.Telemetry.OTLPEndpoint,
		SampleRatio: cfg.Telemetry.SampleRatio,
	})
	if err != nil {
		return fmt.Errorf("init tracer: %w", err)
	}

	rt, err := app.BuildRuntime(*cfg, clock.NewReal(), os.Stdout)
	if err != nil {
		return fmt.Errorf("build runtime: %w", err)
	}
	rt.StartLoops(ctx)

	adminSrv, err := server.NewAdminServer(cfg.Listen.Admin, rt.Metrics.Handler())
	if err != nil {
		return fmt.Errorf("admin server: %w", err)
	}
	adminSrv.Start()
	adminSrv.SetReady(true)

	dataSrv, err := server.NewDataServer(ctx, *cfg, rt.Handler)
	if err != nil {
		return fmt.Errorf("data server: %w", err)
	}
	dataSrv.Start()

	hupCh := make(chan os.Signal, 1)
	notifyReloadSignal(hupCh)
	go handleReloads(ctx, hupCh, cfgPath, rt)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	return app.Drain(app.ShutdownConfig{
		PreStop:      cfg.Timeouts.PreStop,
		DrainTimeout: cfg.Timeouts.Drain,
		OnForced:     func() { rt.Metrics.ShutdownForced.Inc() },
	}, app.ShutdownDeps{
		Admin:       adminSrv,
		Data:        dataSrv,
		CancelLoops: cancelLoops,
		Tracer:      tp,
		Store:       rt.RedisCloser,
	}, sigCh)
}

func handleReloads(ctx context.Context, hupCh <-chan os.Signal, cfgPath string, rt *app.Runtime) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-hupCh:
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reload read error: %v\n", err)
				continue
			}
			if err := rt.Reload(raw); err != nil {
				fmt.Fprintf(os.Stderr, "reload error: %v\n", err)
			}
		}
	}
}
