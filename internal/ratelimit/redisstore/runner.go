package redisstore

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

const defaultRedisTimeout = 5 * time.Millisecond

// Config configures the go-redis client for rate-limiting.
type Config struct {
	Addr     string
	Password string
	DB       int
	PoolSize int
	Timeout  time.Duration
}

// NewClient constructs a *redis.Client with strict 5ms Read, Write, and Pool timeouts
// so pool contention never stalls the proxy hot path.
func NewClient(cfg Config) *redis.Client {
	to := cfg.Timeout
	if to <= 0 {
		to = defaultRedisTimeout
	}
	poolSize := cfg.PoolSize
	if poolSize <= 0 {
		poolSize = 64
	}
	return redis.NewClient(&redis.Options{
		Addr:         cfg.Addr,
		Password:     cfg.Password,
		DB:           cfg.DB,
		PoolSize:     poolSize,
		DialTimeout:  250 * time.Millisecond,
		ReadTimeout:  to,
		WriteTimeout: to,
		PoolTimeout:  to,
		MaxRetries:   0,
	})
}

// Runner adapts a redis.UniversalClient to ratelimit.ScriptRunner.
type Runner struct {
	client redis.UniversalClient
}

// NewRunner constructs a Runner over client.
func NewRunner(client redis.UniversalClient) *Runner {
	return &Runner{client: client}
}

// Run executes s via EVALSHA, automatically loading the script on NOSCRIPT and retrying once.
func (r *Runner) Run(ctx context.Context, s ratelimit.Script, keys []string, args ...any) ([]int64, error) {
	res, err := r.client.EvalSha(ctx, s.SHA, keys, args...).Result()
	if err != nil && isNoScript(err) {
		if loadErr := r.client.ScriptLoad(ctx, s.Source).Err(); loadErr != nil {
			return nil, fmt.Errorf("redis script load: %w", loadErr)
		}
		res, err = r.client.EvalSha(ctx, s.SHA, keys, args...).Result()
	}
	if err != nil {
		return nil, fmt.Errorf("redis evalsha: %w", err)
	}
	return parseIntSlice(res)
}

func isNoScript(err error) bool {
	return strings.Contains(err.Error(), "NOSCRIPT")
}

func parseIntSlice(res any) ([]int64, error) {
	raw, ok := res.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: unexpected type %T", ratelimit.ErrInvalidScriptResult, res)
	}
	out := make([]int64, len(raw))
	for i, item := range raw {
		v, ok := item.(int64)
		if !ok {
			return nil, fmt.Errorf("%w: element %d has type %T", ratelimit.ErrInvalidScriptResult, i, item)
		}
		out[i] = v
	}
	return out, nil
}
