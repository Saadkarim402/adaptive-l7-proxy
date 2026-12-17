# 03 - Proxy Core (`internal/proxy`)

Back to [[README]] · Related: [[01 - System Overview]] · [[02 - Week 1 Notes]]

## Request & Flight Lifecycle (`S3 → S7`)

```mermaid
flowchart TD
    Req["Incoming Request"] --> S3["S3: snap.Match(r)"]
    S3 -->|nil| R404["404 Not Found"]
    S3 -->|matched| Cap["Wrap r.Body in http.MaxBytesReader (10 MiB)"]
    Cap --> Fl["f := NewFlight(onRelease)"]
    Fl --> RP["ReverseProxy.ServeHTTP (FlushInterval = -1)"]

    RP -->|Backend Headers| Mod["ModifyResponse:<br/>resp.Body = TrackedBody{resp.Body, f}"]
    RP -->|Dial / Timeout / Cancel| Err["ErrorHandler:<br/>f.Release() + MapError(err)"]

    Mod -->|EOF or Close| Rel["f.Release()<br/>CAS(false -> true)"]
    Err --> Map["499 Cancel · 504 Timeout · 502 Conn Error"]
    Rel --> Done["onRelease() runs EXACTLY ONCE"]
```

---

## Why Each Piece Exists

### 1. `NewTransport` ([transport.go](file:///c:/Users/Saad/Desktop/adaptive-l7-proxy/internal/proxy/transport.go))
- **`DisableCompression: true`:** A reverse proxy must pass bytes through untouched, never silently decompressing/recompressing.
- **`MaxConnsPerHost: 0`:** Never cap connections inside `http.Transport` — otherwise Go queues requests *after* our adaptive permit is held, polluting RTT measurements.
- **`ForceAttemptHTTP2: true` (for `https` only):** Rejects `h2c` in v1.

### 2. `Flight` + `TrackedBody` ([forward.go](file:///c:/Users/Saad/Desktop/adaptive-l7-proxy/internal/proxy/forward.go))
- Under a mid-stream client cancel, **both** `TrackedBody.Close()` and `ErrorHandler` (plus `defer f.Release()`) can trigger.
- `f.released.CompareAndSwap(false, true)` guarantees `onRelease()` runs **at most once** — zero double-decrements, zero leaked permits.

### 3. `Rewrite` + `X-Forwarded-For`
- Go's `ReverseProxy.Rewrite` strips `X-Forwarded-For` by default to prevent spoofing.
- Because our proxy may sit behind an edge LB (HAProxy), we explicitly copy `pr.In.Header["X-Forwarded-For"]` before `pr.SetXForwarded()` appends the immediate peer IP.

### 4. `MapError`
| Error | HTTP Status |
|---|---|
| `context.Canceled` | `499` (`ClientClosedStatus`) |
| `context.DeadlineExceeded` / `net.Error.Timeout()` | `504` Gateway Timeout |
| Connection refused / reset / EOF before headers | `502` Bad Gateway |

---

## My Takeaways / Questions
- 
