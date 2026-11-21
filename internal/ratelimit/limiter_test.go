package ratelimit

import (
	"testing"
	"time"
)

func TestDecisionDefaults(t *testing.T) {
	d := Decision{
		Allowed:    true,
		Limit:      100,
		Remaining:  99,
		RetryAfter: 0,
		ResetAfter: 1 * time.Second,
		Source:     SourceLocal,
	}

	if !d.Allowed {
		t.Fatal("expected Allowed to be true")
	}
	if d.Source != SourceLocal {
		t.Fatalf("expected SourceLocal, got %v", d.Source)
	}
}
