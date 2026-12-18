# 05 - Graceful Shutdown (`internal/app/shutdown.go`)

Back to [[README]] · Related: [[01 - System Overview]] · [[04 - Load Balancer & Pool]]

## Shutdown Timeline (`SIGTERM`)

```mermaid
sequenceDiagram
    participant OS as OS / Docker
    participant A as Admin (:9102)
    participant D as DataServer (:8443)
    participant T as Tracer / Redis

    OS->>D: SIGTERM received
    D->>A: SetReady(false) -> /readyz returns 503
    Note over D: pre_stop (5s): keep serving normally<br/>while HAProxy deregisters instance
    D->>D: Data.Shutdown(drain=30s)<br/>Close listeners · h1 Connection: close · h2 GOAWAY
    alt Drain completes in time
        Note over D: 100% in-flight requests return 200 OK
    else Drain timeout expires
        D->>D: Data.Close() + OnForced()
    end
    D->>T: Cancel background loops -> Tracer.Shutdown(5s) -> Store.Close()
```

## Key Guarantees
1. **Zero dropped requests during rolling restarts:** `pre_stop` (5s) exceeds HAProxy's check interval (`inter 1s fall 2` ≈ 2–3s), so traffic stops arriving *before* listeners close.
2. **Tracer flushed last:** `TracerProvider.Shutdown` runs *after* `Data.Shutdown` finishes, so spans for drained requests are never lost.
3. **Second signal = immediate exit:** Pressing `Ctrl+C` or sending a second `SIGTERM` during `pre_stop` or `Shutdown` returns `ErrImmediateExit` right away.

---

## My Takeaways / Questions
- 
