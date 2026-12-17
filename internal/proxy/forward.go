package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"
)

// ClientClosedStatus is the conventional status logged when a client cancels mid-request.
const ClientClosedStatus = 499

type flightCtxKey struct{}

// withFlight attaches f to ctx so ReverseProxy hooks can access it.
func withFlight(ctx context.Context, f *Flight) context.Context {
	return context.WithValue(ctx, flightCtxKey{}, f)
}

func flightFromContext(ctx context.Context) *Flight {
	f, _ := ctx.Value(flightCtxKey{}).(*Flight)
	return f
}

// Flight tracks a single in-flight upstream request and guarantees its release hook runs at most once.
type Flight struct {
	start     time.Time
	released  atomic.Bool
	onRelease func()
}

// NewFlight creates a Flight that invokes onRelease at most once when Release() is called.
func NewFlight(onRelease func()) *Flight {
	return &Flight{
		start:     time.Now(),
		onRelease: onRelease,
	}
}

// Release atomically marks the flight finished and invokes onRelease exactly once.
func (f *Flight) Release() {
	if f == nil {
		return
	}
	if f.released.CompareAndSwap(false, true) && f.onRelease != nil {
		f.onRelease()
	}
}

// TrackedBody wraps an upstream response body so that EOF or Close triggers Flight.Release().
type TrackedBody struct {
	io.ReadCloser
	Flight *Flight
}

// Read delegates to the underlying body and releases the flight when io.EOF or an error is reached.
func (tb *TrackedBody) Read(p []byte) (int, error) {
	n, err := tb.ReadCloser.Read(p)
	if err != nil {
		tb.Flight.Release()
	}
	return n, err
}

// Close closes the underlying body and releases the flight.
func (tb *TrackedBody) Close() error {
	err := tb.ReadCloser.Close()
	tb.Flight.Release()
	return err
}

// MapError maps upstream RoundTrip errors to HTTP status codes:
//   - context.Canceled -> 499 (ClientClosedStatus)
//   - context.DeadlineExceeded or net.Error with Timeout() -> 504 (Gateway Timeout)
//   - all other upstream connection/reset errors -> 502 (Bad Gateway)
func MapError(err error) int {
	if errors.Is(err, context.Canceled) {
		return ClientClosedStatus
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// NewBackendProxy constructs a per-backend *httputil.ReverseProxy using the shared transport,
// with FlushInterval = -1 (immediate streaming flush) and an ErrorHandler using MapError.
func NewBackendProxy(target *url.URL, tr *http.Transport, _ time.Duration) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			if xff := pr.In.Header["X-Forwarded-For"]; len(xff) > 0 {
				pr.Out.Header["X-Forwarded-For"] = append([]string(nil), xff...)
			}
			pr.SetXForwarded()
		},
		Transport:     tr,
		FlushInterval: -1, // Stream chunks immediately without buffering.
		ModifyResponse: func(resp *http.Response) error {
			if f := flightFromContext(resp.Request.Context()); f != nil && resp.Body != nil {
				resp.Body = &TrackedBody{
					ReadCloser: resp.Body,
					Flight:     f,
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if f := flightFromContext(r.Context()); f != nil {
				f.Release()
			}
			w.WriteHeader(MapError(err))
		},
	}
}
