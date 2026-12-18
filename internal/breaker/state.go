package breaker

import "time"

type state interface {
	allow(b *Breaker, now int64) bool
	record(b *Breaker, now int64, ok bool)
}

var states = [...]state{
	Closed:   closedState{},
	Open:     openState{},
	HalfOpen: halfOpenState{},
}

type closedState struct{}

func (closedState) allow(_ *Breaker, _ int64) bool {
	return true
}

func (closedState) record(b *Breaker, now int64, ok bool) {
	if ok {
		b.consec.Store(0)
		b.win.record(now, true)
		return
	}

	consec := b.consec.Add(1)
	total, failures := b.win.record(now, false)

	tripConsec := consec >= int32(b.cfg.ConsecFailures)
	tripRatio := int(total) >= b.cfg.MinRequests && float64(failures)/float64(total) >= b.cfg.FailureRatio

	if tripConsec || tripRatio {
		if b.state.CompareAndSwap(uint32(Closed), uint32(Open)) {
			d := b.jitteredDuration(b.cfg.OpenFor)
			b.openFor.Store(d.Nanoseconds())
			b.openedAt.Store(now)
			b.consec.Store(0)
			b.obs.Transition(Closed, Open)
		}
	}
}

type openState struct{}

func (openState) allow(b *Breaker, now int64) bool {
	if now < b.openedAt.Load()+b.openFor.Load() {
		return false
	}
	if b.state.CompareAndSwap(uint32(Open), uint32(HalfOpen)) {
		b.probes.Store(0)
		b.probeOK.Store(0)
		b.obs.Transition(Open, HalfOpen)
	}
	return halfOpenState{}.allow(b, now)
}

func (openState) record(_ *Breaker, _ int64, _ bool) {
	// Stale in-flight request from before breaker opened; ignore.
}

type halfOpenState struct{}

func (halfOpenState) allow(b *Breaker, _ int64) bool {
	for {
		cur := b.probes.Load()
		if cur >= int32(b.cfg.HalfOpenProbes) {
			return false
		}
		if b.probes.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (halfOpenState) record(b *Breaker, now int64, ok bool) {
	b.releaseProbe()

	if !ok {
		if b.state.CompareAndSwap(uint32(HalfOpen), uint32(Open)) {
			prev := time.Duration(b.openFor.Load())
			doubled := prev * 2
			if doubled > b.cfg.MaxOpenFor {
				doubled = b.cfg.MaxOpenFor
			}
			d := b.jitteredDuration(doubled)
			b.openFor.Store(d.Nanoseconds())
			b.openedAt.Store(now)
			b.probeOK.Store(0)
			b.obs.Transition(HalfOpen, Open)
		}
		return
	}

	if b.probeOK.Add(1) >= int32(b.cfg.CloseAfter) {
		if b.state.CompareAndSwap(uint32(HalfOpen), uint32(Closed)) {
			b.consec.Store(0)
			b.probeOK.Store(0)
			b.openFor.Store(b.cfg.OpenFor.Nanoseconds())
			b.win.reset()
			b.obs.Transition(HalfOpen, Closed)
		}
	}
}
