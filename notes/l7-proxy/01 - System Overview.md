# 01 - System Overview

Back to [[README]]

## The 5 Brains of `adaptive-l7-proxy`

```mermaid
flowchart LR
    Client["Client (IPv4 / IPv6)"] --> Proxy

    subgraph Proxy["Adaptive L7 Reverse Proxy"]
        direction TB
        B1["1. L7 Proxy (Body)<br/>TLS 1.2/1.3, h1.1/h2, Streaming"]
        B2["2. P2C Load Balancer (GPS)<br/>Picks lower-load of 2 random backends"]
        B3["3. Circuit Breaker (Fuse)<br/>Closed / Open / HalfOpen peek"]
        B4["4. GCRA Rate Limiter (Meter)<br/>Redis Lua + 64-shard local fallback"]
        B5["5. Vegas+AIMD (Thermostat)<br/>TTFB queue estimate, sheds 503"]
    end

    Proxy --> B1_out["Backend-1"]
    Proxy --> B2_out["Backend-2"]
    Proxy --> B3_out["Backend-3"]
```

## Request Lifecycle (`S1 → S7`)

```mermaid
sequenceDiagram
    participant C as Client
    participant P as Proxy (S1-S7)
    participant R as Redis (GCRA Lua)
    participant B as Backend

    C->>P: HTTPS Request (S1 TLS + S2 ReqID/Trace)
    Note over P: S3 Route Match (atomic Snapshot)
    Note over P: S4 Peek Pool.Eligible() (0 side effects)
    P->>R: S5 EVALSHA gcra.lua (5ms cap)
    R-->>P: {allowed: 1, remaining: 99}
    Note over P: S6 Balancer.Pick -> TryAcquire -> Breaker.Allow
    P->>B: S7 Forward (ReverseProxy)
    B-->>P: 200 OK Headers (TTFB sampled)
    P-->>C: Streamed Body (TrackedBody.Close -> Release)
```

## Why S4 (Peek) → S5 (Rate Limit) → S6 (Admit)?
- **S4 before S5:** If no backend has capacity, shed immediately in ~100–300 ns. Don't waste a Redis round trip.
- **S6 after S5:** Don't acquire an `inflight` slot or breaker probe if the request is going to be `429` rate-limited anyway.

---

## My Takeaways / Questions
- 
