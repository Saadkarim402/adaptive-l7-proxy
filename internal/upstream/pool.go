package upstream

import (
	"net/http/httputil"
	"net/url"
	"sync/atomic"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/balancer"
)

// Backend represents a single upstream server with atomic health and concurrency state.
// In later components, Breaker and adaptive.Limiter plug into these fields.
type Backend struct {
	ID       string
	URL      *url.URL
	Proxy    *httputil.ReverseProxy
	Healthy  atomic.Bool
	Inflight atomic.Int64
	MaxLimit atomic.Int64 // 0 means unlimited until adaptive.Limiter is wired
}

// TryAcquire atomically reserves an in-flight slot if below MaxLimit (or unlimited if <= 0).
func (b *Backend) TryAcquire() bool {
	limit := b.MaxLimit.Load()
	if limit <= 0 {
		b.Inflight.Add(1)
		return true
	}
	for {
		cur := b.Inflight.Load()
		if cur >= limit {
			return false
		}
		if b.Inflight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// Release frees an acquired in-flight slot.
func (b *Backend) Release() {
	b.Inflight.Add(-1)
}

// Pool manages up to 64 backends and implements balancer.View.
type Pool struct {
	Name     string
	Backends []*Backend
	Balancer balancer.Balancer
}

// Len returns the number of backends in the pool (implements balancer.View).
func (p *Pool) Len() int {
	return len(p.Backends)
}

// Load returns the current in-flight count for backend i (implements balancer.View).
func (p *Pool) Load(i int) int64 {
	return p.Backends[i].Inflight.Load()
}

// Eligible returns a bitmask of backends that are healthy and below their concurrency limit.
// Pure peek with zero side effects (S4).
func (p *Pool) Eligible() balancer.Mask {
	var m balancer.Mask
	for i, b := range p.Backends {
		if !b.Healthy.Load() {
			continue
		}
		limit := b.MaxLimit.Load()
		if limit > 0 && b.Inflight.Load() >= limit {
			continue
		}
		m = m.Set(i)
	}
	return m
}

// Admit selects an eligible backend using Balancer.Pick and atomically acquires a permit (S6).
// If acquisition fails due to a concurrent race, it clears that bit and retries.
func (p *Pool) Admit(m balancer.Mask) (*Backend, bool) {
	for m != 0 {
		i, ok := p.Balancer.Pick(p, m)
		if !ok {
			return nil, false
		}
		b := p.Backends[i]
		if !b.TryAcquire() {
			m = m.Clear(i)
			continue
		}
		return b, true
	}
	return nil, false
}
