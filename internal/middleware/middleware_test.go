package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecoverMiddleware(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	panicHandler := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom")
	})

	wrapped := RequestID(Recover(log)(panicHandler))
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 after panic, got %d", rec.Code)
	}
	if !strings.Contains(buf.String(), "boom") {
		t.Fatalf("expected panic message in log, got %s", buf.String())
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	var upstreamSeenID string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamSeenID = r.Header.Get("X-Request-ID")
		if ctxID := RequestIDFromContext(r.Context()); ctxID != upstreamSeenID {
			t.Errorf("context ID %q != header ID %q", ctxID, upstreamSeenID)
		}
		w.WriteHeader(http.StatusOK)
	})

	h := RequestID(next)

	t.Run("valid_inbound_preserved", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", "valid_req-id_1234")
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if got := rec.Header().Get("X-Request-ID"); got != "valid_req-id_1234" {
			t.Fatalf("expected preserved request ID, got %q", got)
		}
		if upstreamSeenID != "valid_req-id_1234" {
			t.Fatalf("expected upstream to see preserved ID, got %q", upstreamSeenID)
		}
	})

	t.Run("invalid_inbound_replaced", func(t *testing.T) {
		invalids := []string{"short", "bad$char!", "has space 1234", strings.Repeat("a", 65)}
		for _, inv := range invalids {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-Request-ID", inv)
			rec := httptest.NewRecorder()

			h.ServeHTTP(rec, req)

			got := rec.Header().Get("X-Request-ID")
			if got == inv || len(got) != 32 || !IsValidRequestID(got) {
				t.Fatalf("invalid ID %q was not replaced properly: got %q", inv, got)
			}
		}
	})
}

func TestAccessLogMiddleware(t *testing.T) {
	t.Run("fields_and_100pct_errors", func(t *testing.T) {
		var buf bytes.Buffer
		log := slog.New(slog.NewJSONHandler(&buf, nil))

		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gw")) // why: test response write
		})

		// Sample ratio = 0.0 -> 2xx dropped, but 502 error MUST still be logged 100%.
		h := RequestID(AccessLog(log, 0.0)(next))
		req := httptest.NewRequest(http.MethodPost, "/api/pay?secret=123", nil)
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if buf.Len() == 0 {
			t.Fatal("expected 502 error to be logged even when sampleRatio=0")
		}

		var entry map[string]any
		if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
			t.Fatalf("invalid JSON log: %v", err)
		}
		if entry["path"] != "/api/pay" {
			t.Fatalf("expected path without query string '/api/pay', got %v", entry["path"])
		}
		if entry["status"] != float64(502) {
			t.Fatalf("expected status 502, got %v", entry["status"])
		}
		if entry["bytes"] != float64(6) {
			t.Fatalf("expected bytes 6, got %v", entry["bytes"])
		}
		if entry["proto"] != "h1" || entry["tls_version"] != "none" {
			t.Fatalf("unexpected proto/tls: %v / %v", entry["proto"], entry["tls_version"])
		}
		if entry["request_id"] == "" {
			t.Fatal("expected non-empty request_id in log")
		}
	})

	t.Run("2xx_skipped_when_sample_zero", func(t *testing.T) {
		var buf bytes.Buffer
		log := slog.New(slog.NewJSONHandler(&buf, nil))

		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})

		h := RequestID(AccessLog(log, 0.0)(next))
		req := httptest.NewRequest(http.MethodGet, "/api/ok", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if buf.Len() != 0 {
			t.Fatalf("expected 200 OK to be sampled out when sampleRatio=0, got %s", buf.String())
		}
	})
}

func FuzzIsValidRequestID(f *testing.F) {
	f.Add("abc12345")
	f.Add("valid_req-id_1234")
	f.Add("")
	f.Add("bad\r\nid")
	f.Add(strings.Repeat("x", 65))

	f.Fuzz(func(t *testing.T, s string) {
		ok := IsValidRequestID(s)
		if ok && (len(s) < 8 || len(s) > 64) {
			t.Fatalf("accepted out-of-bounds length %d", len(s))
		}
	})
}
