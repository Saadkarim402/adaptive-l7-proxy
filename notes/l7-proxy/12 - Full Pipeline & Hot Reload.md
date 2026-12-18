# 12 - Full Pipeline & Hot Reload

> **Packages:** `internal/app/wire.go`, `cmd/proxy/main.go`

## End-to-End Request Pipeline (`S1 -> S7`)
```mermaid
flowchart TD
    IN["HTTPS / HTTP Request"] --> S1["S1: Recover -> RequestID -> AccessLog"]
    S1 --> S2["S2: atomic.Pointer[Snapshot].Match(r) + 10 MiB Cap"]
    S2 --> S3{"S3: adaptive.TryAcquire()"}
    S3 -->|False| SHED["503 X-Proxy-Reason: adaptive_limit"]
    S3 -->|True| S4{"S4: Resilient.Allow() (Redis 5ms -> Local)"}
    S4 -->|Denied| RL429["429 X-Proxy-Reason: rate_limited"]
    S4 -->|Allowed| S5{"S5: pool.Admit(Eligible()) (P2C/RR + Breaker)"}
    S5 -->|None| NO503["503 X-Proxy-Reason: no_healthy_backend"]
    S5 -->|Backend| S6["S6: proxy.Forward() -> Flight CAS-once Release"]
    S6 --> REC["Observe(rtt, Outcome) + Breaker.Record() + Metrics"]
```

## `SIGHUP` Hot Configuration Reload
On Unix (`signals_unix.go`), `SIGHUP` reads the YAML file, calls `config.Parse` + `config.Compile`, and atomically swaps `rt.Cfg.Store(newSnap)`. Active requests continue using the old immutable `Snapshot` pointer with zero locks and zero dropped connections.
