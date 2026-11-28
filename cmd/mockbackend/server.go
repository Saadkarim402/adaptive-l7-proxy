package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var pingPayload = bytes.Repeat([]byte("a"), 1024)

// Semaphore models a finite pool of workers (e.g. 32 threads/DB conns).
// Unlike a buffered channel, it supports FIFO queueing, dynamic resizing via SetLimit,
// and clean removal from the queue if the client cancels mid-wait.
type Semaphore struct {
	mu      sync.Mutex
	running int
	limit   int
	waiters []chan struct{} // FIFO queue of waiting requests
}

// NewSemaphore creates a worker semaphore with the specified capacity limit.
func NewSemaphore(limit int) *Semaphore {
	if limit < 1 {
		limit = 1
	}
	return &Semaphore{limit: limit}
}

// SetLimit updates the worker concurrency limit and unblocks waiting requests if limit increased.
func (s *Semaphore) SetLimit(newLimit int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if newLimit < 1 {
		newLimit = 1
	}
	s.limit = newLimit
	s.drainWaitersLocked()
}

// Acquire requests a worker permit. If all workers are busy, the caller waits
// in FIFO order until a permit frees up or ctx is cancelled.
func (s *Semaphore) Acquire(ctx context.Context) bool {
	s.mu.Lock()
	if s.running < s.limit {
		// Fast path: a worker slot is free right now.
		s.running++
		s.mu.Unlock()
		return true
	}

	// Slow path: all workers busy; enqueue a personal wake-up channel at the back of the line.
	ch := make(chan struct{}, 1)
	s.waiters = append(s.waiters, ch)
	s.mu.Unlock()

	select {
	case <-ch:
		return true
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		// Race guard: if a permit was handed to ch right as ctx cancelled, pass it to the next waiter.
		select {
		case <-ch:
			s.running--
			s.drainWaitersLocked()
		default:
			// Otherwise remove ourselves from the FIFO queue so we don't leak a dead waiter.
			for i, w := range s.waiters {
				if w == ch {
					s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
					break
				}
			}
		}
		return false
	}
}

// Release returns an active worker permit back to the pool.
func (s *Semaphore) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	s.drainWaitersLocked()
}

// QueueDepth returns the number of requests waiting for a worker.
func (s *Semaphore) QueueDepth() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waiters)
}

// Running returns the number of currently active workers.
func (s *Semaphore) Running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *Semaphore) drainWaitersLocked() {
	for len(s.waiters) > 0 && s.running < s.limit {
		ch := s.waiters[0]
		s.waiters = s.waiters[1:]
		s.running++
		ch <- struct{}{}
	}
}

// Server encapsulates the mock backend HTTP endpoints and state.
type Server struct {
	cfg        *ConfigHolder
	sem        *Semaphore
	requests   atomic.Uint64
	inFlight   atomic.Int64
	crashFunc  func(code int)
	httpServer *http.Server
}

// NewServer builds a mock backend server with default configuration.
func NewServer(cfg Config) *Server {
	holder := NewConfigHolder(cfg)
	sem := NewSemaphore(cfg.Workers)
	s := &Server{
		cfg:       holder,
		sem:       sem,
		crashFunc: os.Exit,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", s.handlePing)
	mux.HandleFunc("GET /work", s.handleWork)
	mux.HandleFunc("GET /slow", s.handleSlow)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /admin/config", s.handleGetConfig)
	mux.HandleFunc("POST /admin/config", s.handleUpdateConfig)
	mux.HandleFunc("POST /admin/crash", s.handleCrash)
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	s.httpServer = &http.Server{
		Handler:     mux,
		IdleTimeout: 60 * time.Second, // Ordering rule: must exceed proxy's 30s
	}

	return s
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	s.requests.Add(1)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pingPayload) // why: error not critical on benchmark payload write
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	// Must stay fast and never queue under overload
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n")) // why: health probe static response
}

func (s *Server) handleSlow(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.inFlight.Add(1)
	defer s.inFlight.Add(-1)

	ms := 1000
	if raw := r.URL.Query().Get("ms"); raw != "" {
		if val, err := strconv.Atoi(raw); err == nil && val > 0 {
			ms = val
		}
	}

	select {
	case <-time.After(time.Duration(ms) * time.Millisecond):
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "slept %d ms\n", ms) // why: test response write
	case <-r.Context().Done():
	}
}

func (s *Server) handleWork(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	cfg := s.cfg.Load()

	if cfg.HangPct > 0 && rand.Float64()*100 < cfg.HangPct {
		<-r.Context().Done()
		return
	}

	if cfg.ErrorRate > 0 && rand.Float64() < cfg.ErrorRate {
		status := cfg.ErrorStatus
		if status == 0 {
			status = http.StatusInternalServerError
		}
		w.WriteHeader(status)
		return
	}

	if cfg.Mode == "echo" {
		s.processEcho(w, r, cfg)
		return
	}

	s.processCapacity(w, r, cfg)
}

func (s *Server) processEcho(w http.ResponseWriter, r *http.Request, cfg Config) {
	dur := time.Duration(cfg.LatencyMS * float64(time.Millisecond))
	if cfg.JitterMS > 0 {
		jitter := rand.Float64() * cfg.JitterMS
		dur += time.Duration(jitter * float64(time.Millisecond))
	}

	if dur > 0 {
		select {
		case <-time.After(dur):
		case <-r.Context().Done():
			return
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("echo: done\n")) // why: standard echo response
}

func (s *Server) processCapacity(w http.ResponseWriter, r *http.Request, cfg Config) {
	// Reject immediately with 503 if the waiting line already hit queue_cap.
	if s.sem.QueueDepth() >= cfg.QueueCap && cfg.QueueCap > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("queue full\n")) // why: 503 queue capacity response
		return
	}

	// Wait in line for a worker permit (this wait time is real queueing latency).
	if !s.sem.Acquire(r.Context()) {
		return // Client cancelled while waiting in queue
	}
	defer s.sem.Release()

	s.inFlight.Add(1)
	defer s.inFlight.Add(-1)

	// Simulate realistic variable work time: service_ms * slowdown * lognormal(sigma).
	svcMS := cfg.ServiceMS * cfg.Slowdown
	if cfg.ServiceSigma > 0 {
		svcMS *= math.Exp(rand.NormFloat64() * cfg.ServiceSigma)
	}

	svcDur := time.Duration(svcMS * float64(time.Millisecond))
	if svcDur > 0 {
		select {
		case <-time.After(svcDur):
		case <-r.Context().Done():
			return
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("work: done\n")) // why: standard capacity response
}

func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.cfg.Load()) // why: admin config serialization
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	updated, err := s.cfg.UpdateFromJSON(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, "invalid json config: %v\n", err) // why: error response
		return
	}
	s.sem.SetLimit(updated.Workers)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(updated) // why: return updated configuration
}

func (s *Server) handleCrash(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("crashing\n")) // why: crash ack
	go func() {
		time.Sleep(10 * time.Millisecond)
		s.crashFunc(137)
	}()
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	cfg := s.cfg.Load()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = fmt.Fprintf(w, "# HELP mockbackend_inflight Current in-flight requests\n")  // why: metrics exposition
	_, _ = fmt.Fprintf(w, "mockbackend_inflight %d\n", s.inFlight.Load())              // why: metrics exposition
	_, _ = fmt.Fprintf(w, "# HELP mockbackend_queue_depth Current queued requests\n")  // why: metrics exposition
	_, _ = fmt.Fprintf(w, "mockbackend_queue_depth %d\n", s.sem.QueueDepth())          // why: metrics exposition
	_, _ = fmt.Fprintf(w, "# HELP mockbackend_workers Configured worker capacity\n")   // why: metrics exposition
	_, _ = fmt.Fprintf(w, "mockbackend_workers %d\n", cfg.Workers)                     // why: metrics exposition
	_, _ = fmt.Fprintf(w, "# HELP mockbackend_requests_total Total requests served\n") // why: metrics exposition
	_, _ = fmt.Fprintf(w, "mockbackend_requests_total %d\n", s.requests.Load())        // why: metrics exposition
}
