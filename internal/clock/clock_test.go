package clock

import (
	"testing"
	"time"
)

func TestFakeClock(t *testing.T) {
	fc := NewFake(1000)
	if got := fc.NowNano(); got != 1000 {
		t.Fatalf("expected 1000, got %d", got)
	}

	fc.Advance(500 * time.Millisecond)
	if got := fc.NowNano(); got != 1000+500_000_000 {
		t.Fatalf("expected 500001000, got %d", got)
	}

	fc.Set(2000)
	if got := fc.NowNano(); got != 2000 {
		t.Fatalf("expected 2000, got %d", got)
	}
}

func TestRealClock(t *testing.T) {
	rc := NewReal()
	n1 := rc.NowNano()
	if n1 < 0 {
		t.Fatalf("expected non-negative duration, got %d", n1)
	}
}
