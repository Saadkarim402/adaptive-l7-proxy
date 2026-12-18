package health

import (
	"context"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Config configures active HTTP health probing for an upstream pool.
type Config struct {
	Path               string
	Interval           time.Duration
	Timeout            time.Duration
	UnhealthyThreshold int
	HealthyThreshold   int
}

// Target is the minimal backend surface updated by the health checker.
// Note: health checks never touch Breaker state.
type Target struct {
	URL     string
	Healthy *atomic.Bool
}

// Checker runs one background goroutine per backend with ±20% jittered intervals.
type Checker struct {
	cfg     Config
	client  *http.Client
	targets []Target
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewChecker constructs an active health Checker for the given targets.
func NewChecker(cfg Config, targets []Target) *Checker {
	if cfg.Path == "" {
		cfg.Path = "/healthz"
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 2 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 500 * time.Millisecond
	}
	if cfg.UnhealthyThreshold <= 0 {
		cfg.UnhealthyThreshold = 3
	}
	if cfg.HealthyThreshold <= 0 {
		cfg.HealthyThreshold = 2
	}

	return &Checker{
		cfg:     cfg,
		targets: targets,
		client: &http.Client{
			Timeout: cfg.Timeout,
		},
	}
}

// Start launches one probe goroutine per target until ctx is cancelled or Stop is called.
func (c *Checker) Start(ctx context.Context) {
	cctx, cancel := context.WithCancel(ctx)
	c.cancel = cancel

	for _, tgt := range c.targets {
		c.wg.Add(1)
		go func(t Target) {
			defer c.wg.Done()
			c.probeLoop(cctx, t)
		}(tgt)
	}
}

// Stop cancels all probe goroutines and waits for them to exit.
func (c *Checker) Stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.wg.Wait()
	c.client.CloseIdleConnections()
}

func (c *Checker) probeLoop(ctx context.Context, tgt Target) {
	var consecOK, consecFail int
	for {
		timer := time.NewTimer(jitteredInterval(c.cfg.Interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		if c.probeOnce(ctx, tgt.URL+c.cfg.Path) {
			consecFail = 0
			consecOK++
			if consecOK >= c.cfg.HealthyThreshold {
				tgt.Healthy.Store(true)
			}
		} else {
			consecOK = 0
			consecFail++
			if consecFail >= c.cfg.UnhealthyThreshold {
				tgt.Healthy.Store(false)
			}
		}
	}
}

func (c *Checker) probeOnce(ctx context.Context, targetURL string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close() // why: close health probe response body
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

func jitteredInterval(base time.Duration) time.Duration {
	// ±20% jitter to prevent synchronized health check herds (ARCH §6d).
	factor := 0.8 + rand.Float64()*0.4
	d := time.Duration(float64(base) * factor)
	if d < time.Millisecond {
		return time.Millisecond
	}
	return d
}
