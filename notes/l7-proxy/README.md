# Adaptive L7 Proxy — Learning Vault

Welcome to your **Obsidian learning vault** for `adaptive-l7-proxy`.

## How to Open in Obsidian
1. Open **Obsidian** → **Open folder as vault**.
2. Select: `c:\Users\Saad\Desktop\adaptive-l7-proxy\notes`
3. Everything here is plain Markdown — both you and Antigravity can read and update these notes directly.

---

## Index
- [[01 - System Overview]] — The 5 brains, `S1 → S7` lifecycle, Data Plane vs Control Plane
- [[02 - Week 1 Notes]] — Scaffold, Config/Snapshot, Mockbackend, Server/TLS
- [[03 - Proxy Core (internal-proxy)]] — `NewTransport`, `Flight` CAS-once, `TrackedBody`, `MapError`
- [[04 - Load Balancer & Pool]] — `Mask` (`uint64`), `P2C` (2 ns/op), `RoundRobin` (64B padded), `Pool.Eligible`/`Admit`
- [[05 - Graceful Shutdown]] — `SIGTERM` drain state machine (`/readyz -> 503`, `pre_stop`, `h2 GOAWAY`, tracer flush)
- [[06 - Ingress Middleware]] — `Recover`, `RequestID` validator/generator, sampled JSON `AccessLog`
- [[07 - Circuit Breaker]] — State pattern, 10-bucket window, `State()` peek vs `Allow()` CAS recovery
- [[08 - GCRA Rate Limiter & Local Table]] — GCRA math, `gcra.lua`, IPv6 `/64` key extract, 64-shard pointer-free table
- [[09 - Adaptive Concurrency (Vegas+AIMD)]] — Lock-free `TryAcquire`/`Observe`/`Release`, 64-bucket log histogram, Vegas queue estimate, `minRTTRing` rebase
- [[10 - Resilient Redis Rate Limiter]] — `RedisLimiter`, `go-redis/v9` `EVALSHA`/`NOSCRIPT`, `Resilient` (breaker + 512 bulkhead + 5ms cap + local fallback)
- [[11 - Telemetry (Prometheus & Jaeger)]] — Isolated `proxy_*` Prometheus registry, `Observer` adapters, OTel gRPC Jaeger `:4317`
- [[12 - Full Pipeline & Hot Reload]] — `app.BuildRuntime` (`S1 -> S7` wiring), `cmd/proxy/main.go`, `SIGHUP` atomic `Snapshot` swap

## Quick Links to Repo Docs
- `docs/ARCHITECTURE.md` — Stages S1–S7, metrics, timeouts, failure matrix
- `docs/LLD_AND_REPO_STRUCTURE.md` — Interfaces, package tree, Lua scripts
- `docs/TRADEOFFS.md` — ADRs (interview prep)
- `docs/ANTIGRAVITY_BUILD_PLAN.md` — 5-week ticket plan & rules
