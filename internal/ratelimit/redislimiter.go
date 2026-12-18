package ratelimit

import "context"

// RedisLimiter evaluates rate-limit requests atomically in Redis via ScriptRunner.
type RedisLimiter struct {
	run ScriptRunner
}

// NewRedisLimiter constructs a RedisLimiter backed by run.
func NewRedisLimiter(run ScriptRunner) *RedisLimiter {
	return &RedisLimiter{run: run}
}

// Allow executes the policy's Lua Program against Redis and decodes the Decision.
func (l *RedisLimiter) Allow(ctx context.Context, r Request) (Decision, error) {
	prog := r.Policy.Algorithm.Program()
	raw, err := l.run.Run(ctx, prog.Script(), prog.Keys(r), prog.Args(r.Policy, r.Cost)...)
	if err != nil {
		return Decision{}, err
	}
	d, err := prog.Decode(r.Policy, raw)
	if err != nil {
		return Decision{}, err
	}
	d.Source = SourceRedis
	return d, nil
}
