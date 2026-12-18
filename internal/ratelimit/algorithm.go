package ratelimit

import "context"

// Script holds an embedded Redis Lua script and its precomputed SHA-1 digest.
type Script struct {
	Source string
	SHA    string
}

// Program describes how to execute a rate-limiting algorithm as one atomic Redis script.
type Program interface {
	Script() Script
	Keys(r Request) []string
	Args(p *Policy, cost int64) []any
	// Uniform return contract: []int64{allowed(0/1), remaining, retry_after_us, reset_after_us}
	Decode(p *Policy, raw []int64) (Decision, error)
}

// Algorithm is the Strategy interface for rate-limiting algorithms.
type Algorithm interface {
	Name() string
	Program() Program
}

// ScriptRunner executes Redis Lua scripts (implemented by ratelimit/redisstore).
type ScriptRunner interface {
	Run(ctx context.Context, s Script, keys []string, args ...any) ([]int64, error)
}

// Registry maps algorithm names to implementations; built once at startup and read-only after.
type Registry struct {
	byName map[string]Algorithm
}

// NewRegistry creates an empty algorithm Registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Algorithm)}
}

// Register adds an Algorithm to the registry by Name().
func (r *Registry) Register(a Algorithm) {
	if a == nil {
		return
	}
	r.byName[a.Name()] = a
}

// Get looks up an Algorithm by name.
func (r *Registry) Get(name string) (Algorithm, bool) {
	a, ok := r.byName[name]
	return a, ok
}
