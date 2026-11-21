# ARCHITECTURE — Bulwark

**L7 reverse proxy with a pluggable distributed rate limiter and an adaptive concurrency controller.**

> Language: **Go 1.25+** (verify latest stable on go.dev/dl). Redis **7.2**. Design v1.
> **v1 scope:** GCRA is the only implemented rate-limit algorithm (the `Algorithm`/`Program`/`Registry` interfaces stay); upstream schemes are `http` (HTTP/1.1) and `https` (HTTP/2 + HTTP/1.1); observability is Prometheus + Jaeger (no Grafana); chaos suite is E1–E4. Everything cut is listed under "Post-v1 Stretch" in `ANTIGRAVITY_BUILD_PLAN.md`.
> Stage IDs **S1–S7** below are referenced by every other doc and by tickets.

---

## 0. Read this first

**Non-goals (say these out loud in interviews, they show scoping judgment):**
service discovery (static config + SIGHUP reload), auth, caching, WAF, WebSocket drain tracking (pass-through only), gRPC-specific features, multi-region.

**One deliberate deviation from the brief's stage order.**
The brief orders: Adaptive Limiter -> Distributed Rate Limiter -> Breaker/LB. But a *per-backend* concurrency limit needs to know *which backend*, and that is only decided after load balancing. So the adaptive layer is split in two:

| Part | Where | Side effects | Purpose |
|---|---|---|---|
| **Pre-check (peek)** | S4, before Redis | none | If *no* backend has headroom, shed immediately. Do not spend a Redis round trip or a token on a request that cannot be served. During overload this protects Redis too. |
| **Acquire** | S6, after `Balancer.Pick` | `inflight++` | Atomic CAS on the chosen backend's limit. Authoritative. |

Known cost: a request can pass S4/S5 (token consumed) and lose the CAS race at S6. It gets a 503 and the token is "wasted". Accepted: tokens are cheap, the race window is nanoseconds, and a refund call would add a second Redis round trip under overload, which is exactly when you don't want one.

---

## 1. Request lifecycle

```
 Client (IPv4 / IPv6)
      |
      v   TCP :8443 (tcp4 listener + tcp6 listener with IPV6_V6ONLY=1)
+------------------------------------------------------------------+
| S1  LISTENER + TLS TERMINATION                                   |
|     TLS 1.2/1.3 (AEAD suites only) · ALPN h2 / http/1.1          |
|     ReadHeaderTimeout · MaxHeaderBytes · h2 stream limits        |
+------------------------------------------------------------------+
      | http.Handler
      v
+------------------------------------------------------------------+
| S2  INGRESS (decorators)                                         |
|     Recover -> RequestID -> Trace(root span) -> AccessLog        |
+------------------------------------------------------------------+
      v
+------------------------------------------------------------------+
| S3  ROUTE MATCH   (immutable Snapshot via atomic.Pointer)        |
|     no match ----------------------------------------> 404      |
+------------------------------------------------------------------+
      v
+------------------------------------------------------------------+
| S4  ADAPTIVE ADMISSION PRE-CHECK  (peek: zero side effects)      |
|     mask := Pool.Eligible()                                      |
|       eligible = healthy && inflight < limit && State() != Open  |
|       (State() peeks HalfOpen once OpenFor elapsed: see 1.4)     |
|     mask == 0 -----------------------------------------> 503    |
|                                    (X-Bulwark-Reason: no_capacity)|
+------------------------------------------------------------------+
      v
+------------------------------------------------------------------+
| S5  DISTRIBUTED RATE LIMITER   ratelimit.Limiter                 |
|   Resilient{ bulkhead -> redis-breaker -> 5ms ctx deadline }     |
|     |                                                            |
|     |-- ok ----> RedisLimiter --EVALSHA--> [ Redis 7.2 ]         |
|     |              GCRA (v1; more via Registry, Post-v1)         |
|     |              (single Lua script = atomic, uses Redis TIME) |
|     |                                                            |
|     '-- error / timeout / breaker open / bulkhead full           |
|            -> policy.on_store_failure                            |
|                 local_fallback -> LocalLimiter (sharded GCRA)    |
|                 fail_open      -> allow                          |
|                 fail_closed    -> deny (503 limiter_unavailable) |
|     denied -------------------------------------------> 429     |
+------------------------------------------------------------------+
      v
+------------------------------------------------------------------+
| S6  SELECT + ADMIT   (loop over eligible mask)                   |
|     Balancer.Pick (RoundRobin | P2C least-conn)                  |
|       -> adaptive.TryAcquire()   CAS: inflight < limit           |
|       -> breaker.Allow()  (Open->HalfOpen CAS + probe slot)      |
|     on any refusal: clear bit in mask, re-Pick                   |
|     mask exhausted -------------------------------------> 503   |
+------------------------------------------------------------------+
      v
+------------------------------------------------------------------+
| S7  FORWARD   per-backend ReverseProxy + http.Transport pool     |
|     inject traceparent · dial / TTFB / request deadlines         |
|     RTT sampled at response HEADERS (TTFB)                       |
|     permit released at body EOF / Close (trackedBody)            |
+------------------------------------------------------------------+
      v                                          ^
 [ Upstream backend ] -- status, RTT, err -------'
                                                 |-> adaptive.Observe  (control loop, 4 Hz)
                                                 |-> breaker.Record
                                                 '-> metrics / span
```

### 1.1 Stage contract

| Stage | Rejects with | Side effects | Hot-path cost target (hypothesis, verify in W5) |
|---|---|---|---|
| S1 | 400 / 431 / TLS alert | conn accepted | n/a (kernel + crypto) |
| S2 | 500 on panic | log, span | < 2 µs excl. log write |
| S3 | 404 | none | < 200 ns |
| S4 | 503 `no_capacity` | none | O(backends) atomic loads, < 300 ns for 16 backends |
| S5 | 429 / 503 `limiter_unavailable` | Redis write or local table write | local < 150 ns; Redis = 1 RTT, hard cap 5 ms |
| S6 | 503 `no_capacity` | `inflight++`, probe slot | < 200 ns |
| S7 | 502 / 504 / passthrough | upstream I/O | dominated by upstream |

### 1.2 Response contract

| Condition | Status | Headers |
|---|---|---|
| Rate limited | 429 | `Retry-After` (ceil s, min 1), `RateLimit-Limit`, `RateLimit-Remaining`, `RateLimit-Reset` |
| Shed (no eligible backend / concurrency) | 503 | `Retry-After: 1..3` (**random jitter** to desynchronize clients), `X-Bulwark-Reason: no_capacity` |
| Fail-closed limiter | 503 | `X-Bulwark-Reason: limiter_unavailable` (NOT 429: not the client's fault) |
| Upstream conn error / reset before headers | 502 | |
| Upstream timeout (TTFB or request deadline) | 504 | |
| Client cancelled | logged as 499, **not** counted as upstream failure | |

### 1.3 Outcome classification (feeds breaker and adaptive limiter)

| Upstream outcome | Breaker | Adaptive limiter | RTT sample used? |
|---|---|---|---|
| 2xx / 3xx | success | Success | yes |
| 4xx (incl. 429) | success | Ignore | **no** (fast-fail 4xx would drag min-RTT down) |
| 500 / 502 | failure | Ignore | no |
| 503 / 504 / timeout / conn refused / reset | failure | **Dropped** (multiplicative decrease) | no |
| Client cancel | ignore | Ignore | no |

### 1.4 Breaker recovery path (why S4 peeks and S6 transitions)

`Pool.Eligible()` (S4) must stay side-effect-free, yet an `Open` breaker can only leave `Open` when `Breaker.Allow()` is called (S6). If S4 simply dropped every backend whose raw state is `Open`, `Allow()` would never run again and the breaker would be **stuck Open forever**.

Rule:
- `Breaker.State()` is a pure peek that reports the **effective** state: if raw state is `Open` and `now >= openedAt + openFor` it returns `HalfOpen`, *without mutating anything* (no CAS, no probe slot, no `Transition` event).
- `Pool.Eligible()` keeps a backend in the mask whenever `State() != Open`, so an Open-but-cooled-down backend becomes visible to the balancer.
- S6 `Pool.Admit()` -> `Breaker.Allow()` performs the **actual** transition: CAS `Open -> HalfOpen` (exactly one winner; it emits `Transition`) and then takes a probe slot. Losers of the CAS fall through to the HalfOpen path and compete for the probe slot; a refused probe slot clears the bit and re-picks, as for any other refusal.
- Metrics (`bulwark_breaker_state`) are driven by `Transition` events, not by `State()`, so the gauge reflects real transitions.

---

## 2. Process anatomy: data plane vs control plane

**Data plane (per request, no blocking coordination):** S2–S7. Only atomics, one sharded mutex (local fallback), one pooled network call (Redis).

**Control plane (background, bounded count, owned and stoppable):**

| Goroutine | Count | Period | Writes | Stop |
|---|---|---|---|---|
| net/http conn goroutines | per conn (stdlib) | n/a | n/a | `Server.Shutdown` |
| Active health checker | 1 per backend | 2 s ± 20% jitter | `Backend.Health` (atomic) | ctx cancel |
| Adaptive control loop | 1 per backend | 250 ms window | `limit` (atomic, single writer) | ctx cancel |
| Local-table gauge sampler | 1 | 1 s | metrics only | ctx cancel |
| Config reloader | 1 | on SIGHUP | new `Snapshot` via atomic swap | ctx cancel |
| OTel batch span processor | 1 (SDK) | async | export queue (bounded 2048, drops when full) | `TracerProvider.Shutdown` |
| Signal handler | 1 | | | process exit |

Total background goroutines = `2 × backends + O(1)`. **No goroutine-per-request beyond net/http's own.** Every goroutine has an owner and a `context` cancel path; `goleak` enforces this in tests.

---

## 3. Concurrency & locking strategy

### 3.1 Hot-path rules (invariants; code review blocks violations)

- **H1** No global mutex, ever. Shared mutable state is an atomic, an immutable snapshot, or a *sharded* lock.
- **H2** Config is copy-on-write: `atomic.Pointer[Snapshot]`. Readers do one `Load()`. Reload builds a whole new snapshot, validates, then swaps.
- **H3** Anything keyed by string is resolved to a pointer at config-compile time (policy name -> `*Policy` -> `Algorithm`; metric label sets -> pre-resolved `Counter`/`Histogram` handles). No `map[string]` lookups and no `WithLabelValues` on the hot path (it takes an RLock and allocates).
- **H4** Every blocking or slow operation has a deadline derived from `ctx`. Redis never exceeds 5 ms: enforced three ways (a `context.WithTimeout` in `Resilient.Allow`, go-redis `Read/WriteTimeout`, and go-redis `PoolTimeout`, because the pool-wait default of `ReadTimeout + 1s` would otherwise let connection contention stall a request for over a second).
- **H5** No retries against Redis (a timeout is an ambiguous outcome; retry = more load + double charge).
- **H6** No unbounded structure on the hot path: every map/queue/pool has a fixed cap (see §4).
- **H7** Per-request logging is sampled (2xx: 1%, errors: 100%). `slog` handlers lock on write.
- **H8** Release-exactly-once: the adaptive permit is released by an idempotent `flight` object (atomic CAS) that is invoked on *every* exit path (error, cancel, body close).

### 3.2 State -> primitive map

| Shared state | Primitive | Contention profile | Why this and not a mutex |
|---|---|---|---|
| Config snapshot / route table | `atomic.Pointer` (RCU style) | read-mostly, write ~never | readers never block |
| Pool backend slice | immutable slice (replaced on reload) | none | health/limits are per-backend atomics |
| `Backend.Health` | `atomic.Bool`/`atomic.Uint32` | 1 writer (checker) | |
| Round-robin cursor | `atomic.Uint64` (padded to cache line) | one hot line across cores | acceptable; P2C is the default and has no shared cursor |
| P2C randomness | `math/rand/v2` top-level funcs (per-thread ChaCha8, lock-free) | none | avoids a locked `*rand.Rand` |
| Adaptive `inflight` | `atomic.Int64`, CAS loop `cur < limit` | per backend | CAS never goes over the limit; no lock |
| Adaptive `limit` | `atomic.Int64`, **single writer** (control loop) | none | single-writer removes need for CAS on update |
| Adaptive RTT samples | fixed-size log-bucket histogram of `atomic.Uint64` | 1 atomic add per request | control loop `Swap(0)`s per window |
| Breaker state | `atomic.Uint32` + CAS transitions; bucketed counters (`atomic.Uint32`) | per backend | transitions have exactly one winner; `State()` peek computes the effective `Open -> HalfOpen` from `openedAt + openFor` without writing (§1.4) |
| Local fallback table | **64 shards**, each `sync.Mutex` + pointer-free open-addressed `[]slot` | p(collision) ≈ 1/64 per concurrent pair; critical section ≈ 50 ns | no cross-key contention; shards padded to a cache line |
| Redis in-flight calls | buffered-chan bulkhead (512) with **non-blocking** try-acquire | | full bulkhead -> straight to fallback, never queue |
| Redis connections | go-redis pool (bounded `PoolSize`, `PoolTimeout` 5 ms) | | pool wait is bounded too |
| Metrics | Prometheus atomics (handles pre-resolved) | | |

**False sharing:** hot atomics that different cores write (`inflight`, RR cursor, shard locks) live in structs padded to 64 B. A unit test asserts `unsafe.Sizeof` is a multiple of 64 so a refactor can't silently undo it.

---

## 4. Bounded resources

| Resource | Bound | How |
|---|---|---|
| Local fallback memory | **hard**: `slots × 16 B` (default 2^20 slots = 16 MiB), zero growth, pointer-free so the GC never scans it | fixed table; eviction by min-TAT within probe window (ADR-6) |
| Redis in-flight | 512 per proxy instance | bulkhead |
| Redis connections | `PoolSize` (default 64); pool wait capped by `PoolTimeout` = 5 ms | go-redis |
| Per-backend in-flight | `adaptive.max` (default 1000) | CAS gate |
| Upstream idle conns | `MaxIdleConnsPerHost = min(adaptive.max, 512)` | Transport |
| Request header size | 64 KiB | `MaxHeaderBytes` |
| Request body | 10 MiB default per route | `http.MaxBytesReader` |
| Response/request bodies | streamed, never buffered | `ReverseProxy` + `FlushInterval` |
| Span queue | 2048 (drops, never blocks) | OTel BatchSpanProcessor |
| Pool size | ≤ 64 backends per pool | `Mask` is a `uint64` |
| Process | `GOMEMLIMIT` = 80% of container limit | runtime soft limit |

---

## 5. Deadlines & timeouts (cascade rule: inner deadlines ≪ outer)

| Timeout | Default | Where |
|---|---|---|
| Redis command (the "slow" threshold) | **5 ms** | `context.WithTimeout(ctx, Policy.RedisTimeout)` in `Resilient.Allow` **and** go-redis `ReadTimeout` = `WriteTimeout` = `PoolTimeout` = 5 ms, `MaxRetries` disabled |
| Redis breaker open | 1 s base, ×2 up to 30 s, ±20% jitter | `Resilient` |
| Health check | 500 ms every 2 s | health checker |
| Upstream dial | 1 s | `net.Dialer.Timeout` |
| Upstream TLS handshake | 2 s | Transport |
| Upstream TTFB (`ResponseHeaderTimeout`) | 5 s | Transport (this is the "read timeout" for headers) |
| Upstream total request deadline | 10 s | ctx on outbound request (this is the "write/overall" bound) |
| Downstream `ReadHeaderTimeout` | 5 s | `http.Server` (slowloris defense) |
| Downstream Read / Write / Idle | 30 s / 30 s / 120 s | `http.Server` (Write uses `ResponseController` per-route for streaming) |
| Pre-stop delay | 5 s | shutdown |
| Drain timeout | 30 s | shutdown |

**Idle-connection ordering rule (classic production bug):** proxy-side upstream `IdleConnTimeout` (default 30 s) **must be < backend keep-alive timeout** (mock backend: 60 s). Otherwise the backend closes an idle socket at the same instant the proxy reuses it -> spurious `connection reset` 502s.

**Hidden-queue rule:** do **not** set `MaxConnsPerHost` below the adaptive max for HTTP/1.1 upstreams. `http.Transport` would queue requests invisibly *after* our permit is held, polluting RTT samples with queue time and defeating the limiter. Concurrency is bounded by the adaptive limiter only. For `https` upstreams that negotiate h2, Go opens additional connections when `MAX_CONCURRENT_STREAMS` is hit.

**Transport settings:** `DisableCompression: true` (pass-through; do not transparently decompress), `ForceAttemptHTTP2: true` for `https` upstreams (ALPN negotiates h2 or falls back to HTTP/1.1). v1 upstream schemes are `http` (HTTP/1.1) and `https` only; cleartext HTTP/2 (`h2c`) is Post-v1.

---

## 6. Failure-mode matrix

| # | Failure | Detection | Behavior (default config) | Client sees | Recovery |
|---|---|---|---|---|---|
| 1 | **Redis down** (refused / blackhole) | command error or 5 ms deadline. Redis-breaker trips on 5 consecutive failures **or** ≥50% failures over 2 s with ≥20 calls | Requests in the detection window each pay ≤ 5 ms, then take the policy path. Once Open: **Redis is skipped entirely** (0 added latency), `LocalLimiter` decides. Local limit = `rate / limit_divisor` | `local_fallback`: normal 200/429. `fail_open`: all allowed. `fail_closed`: 503 `limiter_unavailable` | Cooldown (1 s -> 30 s exp. backoff, ±20% jitter) -> HalfOpen: **1 probe at a time**, 3 consecutive successes -> Closed |
| 2 | **Redis slow** (alive, p99 > 5 ms) | deadline exceeded counts as failure; `redis_duration` histogram; `redis_breaker_state` | Slow calls are cut at 5 ms and fall back; fast calls still use Redis. Bulkhead (512) caps in-flight Redis calls so *our abandoned calls don't pile up on an already-struggling Redis*. **No retries** | same as #1, partial | same as #1; exponential cooldown gives hysteresis so it does not flap |
| 3 | **Redis restart / failover loses state** | reconnect event; counters reset | All buckets are "full": one-time burst up to `burst` per active key across the fleet. **Accepted & documented** (bounded by config). Mitigation: replica + `appendonly yes` narrows but does not eliminate the async-replication gap | brief over-admission | self-heals as buckets drain |
| 4 | **Upstream slow** (degraded, not dead) | adaptive window p50 vs min-RTT (queue estimate), timeouts as Dropped | Limit shrinks (Vegas decrease / AIMD ×0.9 on drops). Excess is **shed at S4/S6 immediately** (no queueing). Admitted-request latency stays bounded near the degraded service time instead of growing with queue depth | 503 + `Retry-After` for shed; admitted requests see bounded p99 | Limit regrows (additive) as RTT falls; steady state in tens of seconds |
| 5 | **Upstream OOM-killed / crash-looping** | conn refused/reset -> breaker failure; active health check fails ×3 | Breaker opens in ≲1 s (5 consecutive failures); backend removed from `Eligible`. In-flight requests on that backend get 502. All backends down -> 503 `no_capacity` | 502 for in-flight at crash instant; then traffic shifts to survivors | Once `OpenFor` elapses, `Eligible()` peeks the backend as HalfOpen-eligible, S6 `Allow()` performs the CAS and sends one probe (§1.4); then 2 consecutive healthy checks. Optional **slow-start** (limit restarts at `initial`, grows additively) avoids slamming a cold backend |
| 6 | **Thundering herd** | multiple variants below | | | |
| 6a | Client retry storm after 429/503 | spike in request rate right after shed | `Retry-After` is **jittered**; S4 sheds in ≈ 100 ns (cheaper than serving), no Redis call when no capacity | | |
| 6b | All proxies' breakers half-open simultaneously | | Jittered cooldown (±20%) + max 1 probe per breaker + per-instance independence | | |
| 6c | Redis returns, all proxies flip back at once | | Flip-back is gated by the HalfOpen probe + jitter; fleet-wide burst bounded by `burst` (see #3) | | |
| 6d | Health checkers synchronized | | Check interval jitter ±20% | | |
| 7 | **Proxy SIGTERM** | signal | See §7. Readiness flips first, listener closes after pre-stop, in-flight drain ≤ 30 s | zero errors for in-flight and for new traffic (LB deregisters during pre-stop) | process exits 0 |
| 8 | **Proxy SIGKILL / crash** | edge LB health check | In-flight requests lost. Other instances continue. Redis state unaffected. Local fallback state lost (only matters if Redis is also down) | resets on that instance's in-flight | restart; no warmup required |

**Guarantees (state these in interviews):**
1. The limiter path never makes a request wait longer than 5 ms (plus nothing when the breaker is open).
2. No unbounded memory: every structure in §4 has a cap.
3. A failure of Redis degrades *accuracy* (per-instance limits), never *availability* (unless the policy is explicitly `fail_closed`).
4. An overloaded backend sheds load at the proxy; the proxy's own queue depth is zero by construction (no request queues exist).

---

## 7. Graceful shutdown (`SIGTERM`)

```
t=0      SIGTERM received
         state: Running -> Draining
         /readyz  -> 503              (edge LB marks instance down)
         keep serving normally        (LB propagation window)
t=5s     pre_stop elapsed
         Server.Shutdown(ctx, drain_timeout=30s):
            - listeners closed (no new conns)
            - idle conns closed
            - HTTP/1.1 active conns: response sent with `Connection: close`
            - HTTP/2: GOAWAY sent, existing streams finish
         wait for in-flight (tracked by Shutdown itself)
t<=35s   in-flight complete  -> continue
         OR drain_timeout hit -> Server.Close(), bulwark_shutdown_forced_total++
then     stop health checkers + adaptive control loops (ctx cancel)
         TracerProvider.Shutdown (5 s flush budget)
         close Redis client
         exit 0
2nd SIGTERM/SIGINT at any point -> immediate exit 1
```

Rules:
- `pre_stop` **must exceed** the edge LB's detection time (HAProxy `inter 1s fall 2` ≈ 2-3 s -> 5 s is safe).
- Container runtime grace period must exceed `pre_stop + drain + 5 s flush`: compose `stop_grace_period: 45s`. **Docker's default is 10 s and will SIGKILL you mid-drain.** K8s: `terminationGracePeriodSeconds: 45`.
- Hijacked connections (WebSocket) are not tracked by `Shutdown`; out of scope.

---

## 8. Observability contract

Names are normative: Antigravity must use these exactly. Labels must be bounded (never client IP, user, or path).

### 8.1 Metrics

| Metric | Type | Labels | Definition |
|---|---|---|---|
| `bulwark_http_requests_total` | counter | `route,method,code_class,upstream` | `upstream="none"` for S3/S4/S5 rejects |
| `bulwark_http_request_duration_seconds` | histogram | `route,code_class` | headers received -> last byte written |
| `bulwark_upstream_duration_seconds` | histogram | `upstream` | `RoundTrip` start -> response headers (TTFB) |
| `bulwark_proxy_overhead_seconds` | histogram | `stage` (`ratelimit`,`select`,`pre_upstream_total`) | time **we** add before upstream I/O starts. Buckets: 50µs … 25ms |
| `bulwark_http_inflight_requests` | gauge | | |
| `bulwark_ratelimit_decisions_total` | counter | `policy,decision,source` | decision ∈ allowed/rejected; source ∈ redis/local/fail_open/fail_closed |
| `bulwark_ratelimit_redis_duration_seconds` | histogram | `outcome` (ok/timeout/error) | buckets 100µs … 50ms |
| `bulwark_ratelimit_fallback_total` | counter | `policy,reason,mode` | reason ∈ timeout/error/breaker_open/bulkhead_full |
| `bulwark_ratelimit_redis_breaker_state` | gauge | | 0 closed, 1 open, 2 half-open |
| `bulwark_ratelimit_local_evictions_total` | counter | | min-TAT evictions |
| `bulwark_ratelimit_local_live_keys` | gauge | | sampled 1 Hz |
| `bulwark_adaptive_limit` | gauge | `upstream,backend` | current concurrency limit |
| `bulwark_adaptive_inflight` | gauge | `upstream,backend` | |
| `bulwark_adaptive_min_rtt_seconds` | gauge | `upstream,backend` | |
| `bulwark_adaptive_sample_rtt_seconds` | gauge | `upstream,backend` | last window p50 |
| `bulwark_adaptive_shed_total` | counter | `upstream,reason` | reason ∈ no_capacity/limit_race |
| `bulwark_breaker_state` | gauge | `upstream,backend` | 0/1/2 |
| `bulwark_breaker_transitions_total` | counter | `upstream,backend,from,to` | |
| `bulwark_upstream_healthy` | gauge | `upstream,backend` | |
| `bulwark_shutdown_forced_total` | counter | | drain timeouts |

Plus Go runtime + process collectors.

**RED mapping:** Rate = `requests_total`; Errors = `requests_total{code_class=~"5xx"}` (and separately 429/503-shed so they aren't conflated with real failures); Duration = `request_duration` (end-to-end) vs `upstream_duration` (backend) vs `proxy_overhead` (our tax).

### 8.2 Tracing (OpenTelemetry -> Jaeger via OTLP)

- Propagator: W3C `TraceContext` + `Baggage`. Inbound `traceparent` continues the trace; otherwise start a new root. Outbound requests carry the **proxy's** span as parent.
- Spans: `HTTP {method} {route}` (server, root) -> `ratelimit.check` (attrs: `policy`, `source`, `allowed`) -> `upstream.select` (attrs: `backend`, `attempts`) -> `upstream.roundtrip` (client span; attrs: `upstream`, `backend`, `http.status_code`, `adaptive.limit`, `adaptive.inflight`).
- Span events: `shed`, `breaker.rejected`, `ratelimit.fallback`.
- Sampling: `ParentBased(TraceIDRatioBased(0.05))`; 100% in compose. Optional: attach `trace_id` as a Prometheus exemplar on duration histograms.
- Exporter: OTLP/gRPC `:4317` (Jaeger accepts OTLP natively). Failure to export must never affect requests (async batch, drop on full).

### 8.3 Structured logging (`log/slog`, JSON)

Fields: `ts, level, msg, request_id, trace_id, span_id, method, path` (no query string), `route, upstream, backend, status, bytes, dur_ms, upstream_ms, rl_source, shed_reason, proto` (h1/h2), `tls_version`.
`request_id`: honor inbound `X-Request-ID` if `[A-Za-z0-9-_]{8,64}`, else generate (128-bit hex via `math/rand/v2`; it is a correlation ID, not a secret). Echo in response, forward upstream. Never log headers or bodies.

---

## 9. Ports & endpoints

| Port | Purpose | Notes |
|---|---|---|
| 8443 | Data plane HTTPS (h2 + h1.1) | dual-stack |
| 8080 | Data plane plaintext | benchmarks without TLS |
| 9102 | Admin: `/healthz` (liveness), `/readyz` (readiness; flips on SIGTERM), `/metrics`, `/debug/pprof/*`, `/debug/state` (JSON: limits, breaker states, pool) | **bind to admin interface only; never exposed via edge LB** |
