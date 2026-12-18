package ratelimit

import (
	"crypto/sha1" //nolint:gosec // SHA-1 is required by Redis EVALSHA protocol
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

//go:embed scripts/gcra.lua
var gcraLuaSource string

var gcraScript = func() Script {
	sum := sha1.Sum([]byte(gcraLuaSource)) //nolint:gosec // Redis EVALSHA uses SHA-1
	return Script{
		Source: gcraLuaSource,
		SHA:    hex.EncodeToString(sum[:]),
	}
}()

// ErrInvalidScriptResult is returned when Redis returns an unexpected slice shape.
var ErrInvalidScriptResult = errors.New("invalid rate-limit script result")

// GCRA implements Algorithm and Program for the Generic Cell Rate Algorithm (v1 only).
type GCRA struct{}

// Name returns "gcra".
func (GCRA) Name() string { return "gcra" }

// Program returns the GCRA Lua Program.
func (g GCRA) Program() Program { return g }

// Script returns the embedded GCRA Lua script and its SHA-1 digest.
func (GCRA) Script() Script { return gcraScript }

// Keys returns the single hash-tagged Redis key for Cluster slot affinity.
func (GCRA) Keys(r Request) []string {
	policyName := ""
	if r.Policy != nil {
		policyName = r.Policy.Name
	}
	return []string{"rl:{" + sanitizeHashTag(policyName) + ":" + sanitizeHashTag(r.Key) + "}"}
}

// Args returns [T_us, tau_us, cost] for the GCRA Lua script.
func (GCRA) Args(p *Policy, cost int64) []any {
	if cost < 1 {
		cost = 1
	}
	tUs := p.Period.Microseconds() / p.Rate
	if tUs < 1 {
		tUs = 1
	}
	tauUs := tUs * p.Burst
	return []any{tUs, tauUs, cost}
}

// Decode converts the uniform []int64{allowed, remaining, retry_us, reset_us} into a Decision.
func (GCRA) Decode(p *Policy, raw []int64) (Decision, error) {
	if len(raw) < 4 {
		return Decision{}, fmt.Errorf("%w: expected 4 ints, got %d", ErrInvalidScriptResult, len(raw))
	}
	var limit int64
	if p != nil {
		limit = p.Burst
	}
	return Decision{
		Allowed:    raw[0] == 1,
		Limit:      limit,
		Remaining:  raw[1],
		RetryAfter: time.Duration(raw[2]) * time.Microsecond,
		ResetAfter: time.Duration(raw[3]) * time.Microsecond,
	}, nil
}
