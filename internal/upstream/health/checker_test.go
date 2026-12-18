package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestCheckerThresholdsAndCtxStop(t *testing.T) {
	var failMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var healthy atomic.Bool
	healthy.Store(true)

	chk := NewChecker(Config{
		Path:               "/healthz",
		Interval:           15 * time.Millisecond,
		Timeout:            200 * time.Millisecond,
		UnhealthyThreshold: 3,
		HealthyThreshold:   2,
	}, []Target{{URL: srv.URL, Healthy: &healthy}})

	ctx, cancel := context.WithCancel(context.Background())
	chk.Start(ctx)
	defer func() {
		cancel()
		chk.Stop()
	}()

	// Flip backend to failing -> should transition Healthy=false after 3 failures.
	failMode.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	for healthy.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if healthy.Load() {
		t.Fatal("expected backend to become unhealthy after 3 failed probes")
	}

	// Recover backend -> should transition Healthy=true after 2 successes.
	failMode.Store(false)
	deadline = time.Now().Add(2 * time.Second)
	for !healthy.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !healthy.Load() {
		t.Fatal("expected backend to become healthy after 2 successful probes")
	}
}
