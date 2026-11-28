package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	addr := flag.String("addr", ":9001", "TCP address to listen on")
	mode := flag.String("mode", "capacity", "Operating mode: 'echo' or 'capacity'")
	workers := flag.Int("workers", 32, "Initial worker capacity")
	serviceMS := flag.Float64("service-ms", 20.0, "Base service time in ms")
	flag.Parse()

	cfg := DefaultConfig()
	cfg.Mode = *mode
	cfg.Workers = *workers
	cfg.ServiceMS = *serviceMS

	srv := NewServer(cfg)
	srv.httpServer.Addr = *addr

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to listen on %s: %v\n", *addr, err)
		os.Exit(1)
	}

	fmt.Printf("mockbackend listening on %s (mode=%s, workers=%d, service=%.1fms)\n",
		ln.Addr().String(), cfg.Mode, cfg.Workers, cfg.ServiceMS)

	// Start serving in a background goroutine so main can block on OS shutdown signals.
	go func() {
		if err := srv.httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
		}
	}()

	// Wait for SIGINT (Ctrl+C) or SIGTERM (docker stop), then drain gracefully.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	fmt.Println("shutting down mockbackend...")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.httpServer.Shutdown(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "shutdown error: %v\n", err)
	}
}
