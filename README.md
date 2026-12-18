# adaptive-l7-proxy

A high-performance, self-protecting **Adaptive L7 Reverse Proxy & Distributed Rate Limiter** written in Go. It is engineered for bounded tail latency, zero-allocation hot-path routing, and graceful degradation under traffic spikes, slow backends, and dependency outages.

## Core Functionality

- **Dual-Stack TLS & Streaming Reverse Proxy:** Separate IPv4 (`tcp4`) and IPv6 (`tcp6`, `IPV6_V6ONLY=1`) listeners with TLS 1.2/1.3, HTTP/2 ALPN, atomic certificate hot-reload, zero-buffer streaming (`FlushInterval = -1`), and CAS-once permit tracking (`Flight` + `TrackedBody`).
- **Load Balancing & Active Health Checking:** Power-of-Two-Choices (`P2C`) and cache-line-padded `RoundRobin` over a `uint64` eligibility bitmask (`0 allocs/op`), paired with jittered active HTTP health probes.
- **Per-Backend Circuit Breakers:** Lock-free 10-bucket sliding-window breakers (`Closed` → `Open` → `HalfOpen`) with exponential backoff + jitter and non-mutating `State()` peeks.
- **Distributed GCRA Rate Limiter + Local Fallback:** Atomic Redis Lua (`EVALSHA` with `NOSCRIPT` recovery) bounded by a circuit breaker, `512`-cap bulkhead, and `5ms` timeout (`Read`/`Write`/`Pool`/ctx), seamlessly falling back to a 64-shard pointer-free local table (`0 allocs/op`) when Redis degrades.
- **Adaptive Concurrency Control (Vegas+AIMD):** Lock-free `TryAcquire`/`Release` hot path with a 64-bucket log-scale RTT histogram (`0 allocs/op`) estimating backend queue depth via Little's Law (`q = L · (1 - minRTT / RTT)`) to shed excess load before backend queues explode.
- **Zero-Downtime Operations:** `SIGHUP` atomic configuration hot-reload, `SIGTERM` graceful draining (`/readyz → 503`, `pre_stop`, HTTP/2 `GOAWAY`), Prometheus `proxy_*` metrics (`/metrics` on `:9102`), and OpenTelemetry Jaeger tracing (`:4317`).

## Architecture

```mermaid
flowchart LR
    C["Client (HTTPS h2 / h1.1)"] --> S1["S1: Dual-Stack TLS + Middleware<br/>Recover · RequestID · AccessLog"]
    S1 --> S2["S2: Atomic Snapshot Route Match<br/>+ 10 MiB Body Cap"]
    S2 --> S3["S3: Adaptive Concurrency<br/>Vegas+AIMD · 64-Bucket Log Hist"]
    S3 -->|Shed| R503["503 X-Proxy-Reason: adaptive_limit"]
    S3 --> S4["S4: Distributed GCRA Rate Limiter"]
    S4 -->|Primary 5ms + Breaker + Bulkhead| REDIS[("Redis 7.2<br/>EVALSHA gcra.lua")]
    S4 -->|Outage Fallback| LOCAL["64-Shard Local Table<br/>min-TAT Eviction"]
    S4 -->|Deny| R429["429 X-Proxy-Reason: rate_limited"]
    S4 --> S5["S5: Upstream Pool + P2C / RR<br/>Breaker.Allow() + Health"]
    S5 --> S6["S6: Streaming ReverseProxy<br/>Flight + TrackedBody CAS Release"]
    S6 --> BE["Backend Cluster"]

    subgraph Control["Control Plane (Background)"]
        HC["Active Health Checker (±20% Jitter)"] --> S5
        VL["Adaptive 4 Hz Tick Loop"] --> S3
        HUP["SIGHUP Atomic Snapshot Reload"] --> S2
        ADM["Admin :9102 (/healthz, /readyz, /metrics)"] --> PROM["Prometheus"]
        OTEL["OTel Batcher"] --> JAEGER["Jaeger :4317"]
    end
```

## Benchmarks

Open-loop load benchmarks (`B0–B7` against `cmd/mockbackend` using constant-arrival-rate generators to avoid coordinated omission) will be published here once the benchmark suite is executed.

| Benchmark | Scenario | Offered RPS | 2xx p50 | 2xx p99 | Shed / 429 % | Notes |
| :--- | :--- | :---: | :---: | :---: | :---: | :--- |
| `B0` | Baseline direct to mockbackend | — | — | — | — | *Pending run* |
| `B1` | Proxy passthrough (knee discovery) | — | — | — | — | *Pending run* |
| `B2` | P2C vs RoundRobin under heterogenous load | — | — | — | — | *Pending run* |
| `B3` | Distributed GCRA (Redis healthy) | — | — | — | — | *Pending run* |
| `B4` | Redis outage → 64-shard local fallback | — | — | — | — | *Pending run* |
| `B5` | 5x backend slowdown (Adaptive ON vs OFF) | — | — | — | — | *Pending run* |
| `B6` | Backend crash → Circuit Breaker isolation | — | — | — | — | *Pending run* |
| `B7` | `SIGTERM` rolling drain (zero dropped 2xx) | — | — | — | — | *Pending run* |

## Quick Start

```bash
# Generate local dev TLS certs
go run ./scripts/gencerts

# Run linter, unit tests, and race detector
make lint test race

# Start the proxy
go run ./cmd/proxy -config configs/proxy.example.yaml
```
