# 06 - Ingress Middleware (`internal/middleware`)

Back to [[README]] · Related: [[01 - System Overview]] · [[03 - Proxy Core (internal-proxy)]]

## S2 Decorator Chain

```mermaid
flowchart LR
    Req["S1 TLS Listener"] --> Rec["Recover(log)<br/>panic -> 500 + stack"]
    Rec --> RID["RequestID<br/>validate [A-Za-z0-9-_]{8,64}<br/>or 128-bit hex"]
    RID --> Log["AccessLog(log, 0.01)<br/>errors 100% · 2xx 1%"]
    Log --> S3["S3 Proxy Handler"]
```

## Key Design Points
1. **`Recover`:** Catches panics so one bad request never crashes the proxy process, while re-panicking `http.ErrAbortHandler` per `net/http` rules.
2. **`RequestID`:** Validates inbound `X-Request-ID` to block header/log injection (`\r\n`, spaces, oversized strings). Valid IDs are preserved; invalid/missing ones get a 32-char hex ID (`math/rand/v2`), echoed in the response and forwarded upstream.
3. **`AccessLog`:** Wraps `http.ResponseWriter` (with `Unwrap()` for `http.Flusher`) to capture `status` and `bytes`. Logs JSON via `log/slog` **without** query strings (`r.URL.Path`), sampling `2xx` at 1% so `slog`'s write lock stays off the hot path while logging 100% of errors.

---

## My Takeaways / Questions
- 
