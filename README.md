# adaptive-l7-proxy

An **Adaptive L7 Reverse Proxy & Distributed Rate Limiter** written in Go, designed for bounded tail latency, zero-allocation hot-path routing, and graceful degradation when dependencies fail.

## Architecture Overview

Every incoming HTTPS/HTTP request flows through a deterministic 7-stage pipeline (`S1 -> S7`), separating lock-free **data-plane** hot paths from background **control-plane** loops:

```
Client (TLS 1.2/1.3, h2 / h1.1)
  │
  ▼
[S1] Ingress Server & Middleware
     ├─ Dual-stack tcp4 + tcp6 listeners (IPV6_V6ONLY=1), atomic TLS cert hot-reload
     └─ Recover (panic -> 500) -> RequestID (128-bit trace ID) -> Sampled AccessLog
  │
  ▼
[S2] Route Match & Body Cap
     └─ Atomic immutable Snapshot (zero-lock lookup), 10 MiB body limit
  │
  ▼
[S3] Adaptive Concurrency Limiter (Vegas+AIMD)
     └─ Lock-free TryAcquire() CAS (0 allocs/op) + 64-bucket log RTT histogram
  │
  ▼
[S4] Distributed GCRA Rate Limiter + Local Fallback
     ├─ Primary: Redis Lua (EVALSHA) bounded by breaker + 512-cap bulkhead + 5ms timeout
     └─ Fallback: 64-shard pointer-free local Table (min-TAT eviction, 0 allocs/op)
  │
  ▼
[S5] Upstream Pool & Load Balancer
     ├─ Pool.Eligible() peeks Circuit Breaker State() != Open + Health Status
     └─ P2C (Power-of-Two-Choices, inflight comparison) or 64B-padded RoundRobin
  │
  ▼
[S6] ReverseProxy Forwarding Core
     ├─ Streaming FlushInterval=-1, Flight + TrackedBody CAS-once permit release
     └─ Error mapping (499 / 502 / 504)
  │
  ▼
[S7] Telemetry & Graceful Shutdown
     ├─ Isolated Admin Server (:9102): /healthz, /readyz, /metrics (Prometheus proxy_*)
     └─ SIGTERM drain: /readyz -> 503, pre_stop wait, h1 close / h2 GOAWAY
```

## Implemented Packages

| Package | Responsibility | Status |
| :--- | :--- | :--- |
| `internal/clock` | Monotonic `Real` and deterministic `Fake` clock | Built |
| `internal/config` | YAML parser, strict field validator, immutable atomic `Snapshot` | Built |
| `cmd/mockbackend` | Finite-capacity M/G/c backend simulator for load & chaos testing | Built |
| `internal/server` | Dual-stack `tcp4`/`tcp6` TLS server + isolated `:9102` Admin server | Built |
| `internal/proxy` | Streaming `ReverseProxy`, `Flight` + `TrackedBody` CAS-once release | Built |
| `internal/balancer` | Pure stdlib `Mask`, `P2C`, and 64B-padded `RoundRobin` (`0 allocs/op`) | Built |
| `internal/app` | `SIGTERM` graceful shutdown state machine (`shutdown.go`) | Built |
| `internal/middleware` | `Recover`, `RequestID`, and sampled JSON `AccessLog` | Built |
| `internal/breaker` | Sliding 10-bucket circuit breaker with `State()` peek & `Allow()` CAS | Built |
| `internal/upstream` | `Pool` (`Eligible`/`Admit`) + `health.Checker` active jittered probing | Built |
| `internal/ratelimit` | GCRA math, `gcra.lua`, `RedisLimiter`, `Resilient` decorator, `local.Table` | Built |
| `internal/ratelimit/redisstore` | `go-redis/v9` `ScriptRunner` (`EVALSHA` -> `NOSCRIPT` -> `SCRIPT LOAD`) | Built |
| `internal/adaptive` | `VegasAIMD`, `AIMD`, `minRTTRing`, 64-bucket log histogram (`0 allocs/op`) | Built |
| `internal/telemetry` | Prometheus `proxy_*` metrics & OpenTelemetry Jaeger (`:4317`) tracing | Planned |
| `internal/app/wire.go` | Full `S1 -> S7` wiring & `SIGHUP` config hot-reload | Planned |
| `deploy/`, `loadtest/`, `test/chaos/` | Docker Compose stack, `B0–B7` benchmarks, `E1–E4` chaos suite | Planned |

## Engineering Guardrails
- **Dependency Isolation (`depguard`):** Core packages (`ratelimit`, `adaptive`, `breaker`, `balancer`) import Go stdlib + `internal/clock` only.
- **Verification Gate:** `make lint test race` (`golangci-lint`, unit tests, and `-race` detector) must pass with zero issues before moving between components.
- **Docs & Learning Vault:** Living interactive architecture diagram in [`docs/architecture.html`](docs/architecture.html) and component Mermaid notes in [`notes/l7-proxy/`](notes/l7-proxy/README.md).
