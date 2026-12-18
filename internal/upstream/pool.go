package upstream

import (
	"net/http/httputil"
	"net/url"
	"sync/atomic"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/balancer"
	"github.com/Saadkarim402/adaptive-l7-proxy/internal/breaker"
)

// Backend represents a single upstream server with atomic health, breaker, and concurrency state.
type Backend struct {
	ID       string
	URL      *url.URL
	Proxy    *httputil.ReverseProxy
	Healthy  atomic.Bool
	Breaker  *breaker.Breaker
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

// Eligible returns a bitmask of backends that are healthy, not Open (or cooled down
// enough to peek HalfOpen), and below their concurrency limit. Zero side effects (S4).
func (p *Pool) Eligible() balancer.Mask {
	var m balancer.Mask
	for i, b := range p.Backends {
		if !b.Healthy.Load() {
			continue
		}
		if b.Breaker != nil && b.Breaker.State() == breaker.Open {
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

// Admit selects an eligible backend using Balancer.Pick and acquires:
//  1. Limiter permit (cheap, reversible)
//  2. Breaker slot (performs Open->HalfOpen CAS; rolls back limiter on refusal)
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
		if b.Breaker != nil && !b.Breaker.Allow() {
			b.Release()
			m = m.Clear(i)
			continue
		}
		return b, true
	}
	return nil, false
}
