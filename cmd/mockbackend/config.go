package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sync/atomic"
)

// Config defines the runtime behavior of the mock backend.
// It can be updated live via POST /admin/config during chaos tests.
type Config struct {
	Mode         string  `json:"mode"`          // "capacity" (M/G/c worker queue) or "echo" (fixed delay)
	LatencyMS    float64 `json:"latency_ms"`    // base delay in echo mode
	JitterMS     float64 `json:"jitter_ms"`     // random extra delay [0, jitter_ms) in echo mode
	ErrorRate    float64 `json:"error_rate"`    // probability [0.0, 1.0] of returning ErrorStatus
	ErrorStatus  int     `json:"error_status"`  // HTTP status returned when ErrorRate triggers
	Workers      int     `json:"workers"`       // max concurrent requests in capacity mode
	ServiceMS    float64 `json:"service_ms"`    // mean work duration per request in capacity mode
	ServiceSigma float64 `json:"service_sigma"` // lognormal variance (0 = deterministic service time)
	Slowdown     float64 `json:"slowdown"`      // multiplier on ServiceMS (e.g. 5.0 = 5x slower backend)
	QueueCap     int     `json:"queue_cap"`     // max queued requests before rejecting with 503
	HangPct      float64 `json:"hang_pct"`      // percentage [0, 100] of requests that hang until client cancels
}

// DefaultConfig returns a standard default capacity-mode configuration.
func DefaultConfig() Config {
	return Config{
		Mode:         "capacity",
		LatencyMS:    0,
		JitterMS:     0,
		ErrorRate:    0.0,
		ErrorStatus:  500,
		Workers:      32,
		ServiceMS:    20,
		ServiceSigma: 0.3,
		Slowdown:     1.0,
		QueueCap:     10000,
		HangPct:      0.0,
	}
}

// ConfigHolder safely stores and atomically swaps Config snapshots.
type ConfigHolder struct {
	val atomic.Pointer[Config]
}

// NewConfigHolder creates a holder initialized with cfg.
func NewConfigHolder(cfg Config) *ConfigHolder {
	h := &ConfigHolder{}
	h.val.Store(&cfg)
	return h
}

// Load returns the current immutable Config snapshot.
func (h *ConfigHolder) Load() Config {
	return *h.val.Load()
}

// Store atomically replaces the active Config with a copy of cfg.
func (h *ConfigHolder) Store(cfg Config) {
	clone := cfg
	h.val.Store(&clone)
}

// UpdateFromJSON parses JSON from r, validates it, and atomically stores it.
func (h *ConfigHolder) UpdateFromJSON(r io.Reader) (Config, error) {
	current := h.Load()
	dec := json.NewDecoder(r)
	if err := dec.Decode(&current); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}

	if current.Workers < 1 {
		current.Workers = 1
	}
	if current.Slowdown <= 0 {
		current.Slowdown = 1.0
	}
	if current.QueueCap < 0 {
		current.QueueCap = 0
	}
	if current.ErrorStatus == 0 {
		current.ErrorStatus = 500
	}

	h.Store(current)
	return current, nil
}
