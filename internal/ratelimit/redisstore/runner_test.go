package redisstore

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Saadkarim402/adaptive-l7-proxy/internal/ratelimit"
)

func TestRunnerGCRA_AllowDenyAndNoScriptRecovery(t *testing.T) {
	mr := miniredis.RunT(t)
	client := NewClient(Config{Addr: mr.Addr(), Timeout: 50 * time.Millisecond})
	defer func() { _ = client.Close() }() // why: test cleanup

	lim := ratelimit.NewRedisLimiter(NewRunner(client))
	pol := &ratelimit.Policy{
		Name:         "api",
		Rate:         10,
		Period:       time.Second,
		Burst:        2,
		Algorithm:    ratelimit.GCRA{},
		RedisTimeout: 50 * time.Millisecond,
	}
	req := ratelimit.Request{Policy: pol, Key: "10.0.0.1", Cost: 1}

	// First two requests consume burst=2 (with initial allow=true); third must deny.
	for i := 0; i < 2; i++ {
		d, err := lim.Allow(context.Background(), req)
		if err != nil {
			t.Fatalf("req %d unexpected err: %v", i, err)
		}
		if !d.Allowed || d.Source != ratelimit.SourceRedis {
			t.Fatalf("req %d got allowed=%v source=%v", i, d.Allowed, d.Source)
		}
	}

	d, err := lim.Allow(context.Background(), req)
	if err != nil {
		t.Fatalf("req 3 unexpected err: %v", err)
	}
	if d.Allowed {
		t.Fatalf("expected req 3 to be denied, got allowed=true")
	}
	if d.RetryAfter <= 0 {
		t.Fatalf("expected positive RetryAfter on denial, got %v", d.RetryAfter)
	}

	// Flush scripts to verify NOSCRIPT -> SCRIPT LOAD -> retry-once recovery.
	if err := client.ScriptFlush(context.Background()).Err(); err != nil {
		t.Fatalf("script flush: %v", err)
	}
	if _, err := lim.Allow(context.Background(), req); err != nil {
		t.Fatalf("expected NOSCRIPT recovery to succeed, got %v", err)
	}
}
