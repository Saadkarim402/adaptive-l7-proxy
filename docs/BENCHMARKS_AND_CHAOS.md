# BENCHMARKS AND CHAOS — Bulwark

All numeric targets in this file are **hypotheses to be confirmed or replaced by your measurements**. Publish what you measure, including the embarrassing results and what you changed because of them. That is what makes the project credible.

---

## 1. Measurement principles (non-negotiable)

1. **Open-loop for latency, closed-loop only for finding the knee.** Closed-loop generators (`wrk`, k6 VU loops) slow down when the system slows down, hiding tail latency (**coordinated omission**). Latency numbers must come from constant-arrival-rate tools: `wrk2 -R`, k6 `constant-arrival-rate`, `h2load --rps`.
2. **Same absolute offered rate across all rows** when comparing latency (rate = 50% of the B1 knee). Never compare p99 of two systems at different load.
3. **Separate CPU sets** for load generator, proxy, backends, Redis (`--cpuset-cpus`). Load generator must never be the bottleneck (check its CPU < 70%).
4. **Linux host or Linux VM.** Docker Desktop on macOS/Windows adds virtualized networking that distorts latency. If that's all you have, say so in the README.
5. **Set `GOMAXPROCS` explicitly** to the container CPU limit and log it at startup (Go 1.25+ is cgroup-aware by default; don't rely on it silently).
6. **Warm-up 30 s discarded; 120 s measured; 3 runs; report median and min/max.** Reset Redis (`FLUSHALL`) between runs.
7. **Record the environment** in every result file: CPU model, cores, RAM, kernel, Go version, Docker version, git SHA, config hash.
8. **Percentiles from histograms** (HdrHistogram in wrk2/k6 output or Prometheus histograms), never averaged percentiles.
9. For shed/limited traffic, **report p99 of successful (2xx) responses separately**; a 503 returns in microseconds and drags the combined p99 down.

---

## 2. Topology (`deploy/docker-compose.yml`) [DELEGATE]

```
                      +-----------+
   k6 / wrk2 / h2load |  haproxy  |  mode tcp, :8443 -> proxy-1,proxy-2 (TLS passthrough)
   ------------------>|   edge    |  health: option httpchk GET /readyz  port 9102  inter 1s fall 2 rise 2
                      +-----+-----+
                  +---------+---------+
                  v                   v
            +-----------+       +-----------+
            |  proxy-1  |       |  proxy-2  |   cpus: 2, mem_limit: 512m, GOMAXPROCS=2, GOMEMLIMIT=400MiB
            +--+--+--+--+       +--+--+--+--+   stop_grace_period: 45s   (default 10s would SIGKILL mid-drain)
   OTLP :4317  |  |  | :6379          |  |
        +------+  |  +---------+      |  |
        v         |            v      v  v
   +--------+     |       +-----------------+      +-------------------------------+
   | jaeger |     |       |   toxiproxy     |----->| redis 7.2  (--save "" --appendonly no
   +--------+     |       | :16379 -> redis |      |            --maxmemory 256mb)  |
                  |       | Redis link only |      +-------------------------------+
                  |       +-----------------+
                  v
            +------------+  +-------------+  +-------------+
            | backend-1  |  | backend-2   |  | backend-3   |    cmd/mockbackend, cpus: 1
            +------------+  +-------------+  +-------------+
   prometheus (scrapes proxy-1/2:9102, backends:/metrics, redis_exporter; UI/graphs on :9090)
```

| Item | Spec |
|---|---|
| Network | user-defined bridge, `enable_ipv6: true`, ULA subnet `fd00:b01a::/64`. Prove dual-stack: `curl -6 -k https://[::1]:8443/ping` and `curl -4 ...` both work |
| Compose profiles | `core` (proxies, redis, backends, edge), `obs` (prometheus, jaeger), `chaos` (toxiproxy), `load` (k6). No Grafana in v1 |
| Proxy admin | `listen.admin: ":9102"` inside the container network; **not published** through the edge LB |
| Proxy config | `configs/compose.yaml`; `limit_divisor: 2` (2 proxies) |
| Direct vs via-toxiproxy | proxies reach Redis at `toxiproxy:16379` **only in `chaos` profile**; backends are always reached directly (backend-link fault injection is Post-v1); benchmarks connect directly (toxiproxy adds a hop) |
| `make` targets | `up`, `down`, `bench-matrix`, `chaos E=1..4`, `chaos-all`, `certs` |

### 2.1 Mock backend spec (`cmd/mockbackend`) [DELEGATE]

A pure `time.Sleep` backend **cannot reproduce congestion** (infinite parallelism: latency never depends on load). The mock must model a **finite-capacity server**.

| Endpoint | Behavior |
|---|---|
| `GET /ping` | 1 KiB body, no delay (benchmarks) |
| `GET /work` | behavior per current `mode` |
| `GET /slow?ms=N` | sleeps N ms (SIGTERM drain test: long in-flight requests) |
| `GET /healthz` | always 200, never queued, not affected by mode |
| `POST /admin/config` | runtime config (JSON below). `GET /admin/config` returns current |
| `POST /admin/crash` | `os.Exit(137)` (simulated OOM-kill) |
| `GET /metrics` | Prometheus: in-flight, queue depth, service-time histogram |

```json
{ "mode": "echo|capacity", "latency_ms": 0, "jitter_ms": 0,
  "error_rate": 0.0, "error_status": 500,
  "workers": 32, "service_ms": 20, "service_sigma": 0.3,   // lognormal service time
  "slowdown": 1.0,                                          // multiplies service_ms (the "5x slowdown" knob)
  "queue_cap": 10000, "hang_pct": 0.0 }
```

`capacity` mode: a FIFO semaphore with `workers` permits; each request holds a permit for `service_ms × slowdown × lognormal(σ)`; waiting time in the queue is real latency; beyond `queue_cap` return 503. This is an M/G/c queue: latency rises sharply as utilization → 1 — exactly the behavior the adaptive limiter must handle.
HTTP keep-alive idle timeout **60 s** (must exceed proxy upstream `idle_conn_timeout` of 30 s; ARCH §5).

---

## 3. Benchmark matrix (publish in README)

**Workload:** `GET /ping`, 1 KiB response, 256 connections (h1) / 64 conns × 10 streams (h2), Redis policy `rate: 1,000,000 / 1s, burst: 1,000,000` in Redis rows (never rejects: we measure *overhead*, not rejection). Tracing off unless stated.

| ID | Configuration | Question it answers |
|---|---|---|
| **B0** | Load generator -> mock backend directly | The floor: backend + generator + network. Everything else is relative to this |
| **B1** | Proxy passthrough: HTTP/1.1 plaintext, no limiter, `adaptive: none`, no tracing | Pure proxy tax |
| **B2** | B1 + TLS 1.3 (h1.1) | Cost of TLS termination |
| **B3** | B1 + TLS, h2 downstream -> h1.1 upstream | Cost of h2 framing/flow control |
| **B4** | B1 + adaptive limiter (`vegas_aimd`) | Hot-path cost of the CAS gate + histogram |
| **B5** | B1 + Redis GCRA (Lua) | Cost of one Redis RTT in the path (GCRA is the only v1 algorithm) |
| **B6** | B1 + local fallback only (Redis stopped, breaker Open, steady state) | Cost and ceiling of the fallback path |
| **B7** | Everything: TLS + h2 + adaptive + Redis GCRA + tracing @5% + metrics + JSON logs @1% sample | Realistic production configuration |

### 3.1 Procedure per row

1. **Knee search (closed-loop allowed):** k6 `ramping-arrival-rate` (or `wrk2` steps) from 10% -> 150% of expected capacity; the **knee** = highest rate with error rate < 0.1% **and** p99 < 50 ms. Record RPS@knee.
2. **Latency at fixed load (open-loop):** offered rate = **50% of B1's knee**, identical for every row, 120 s measured. Record p50 / p95 / p99 / p99.9 / max.
3. **Resource use during step 2:** proxy CPU (cores), RSS (MiB, `docker stats` or `/proc/<pid>/status VmRSS`), Go heap in-use, **allocs/request** (`/gc/heap/allocs:objects` delta ÷ requests), GC pause p99 (`runtime/metrics /sched/pauses/total/gc:seconds`), goroutine count, Redis ops/s and Redis CPU (`redis-cli INFO commandstats` / `INFO cpu`).
4. **Memory stability:** B7 for 30 min at 50% load: RSS must be flat (±5%) after warm-up. Include the RSS-over-time chart.

### 3.2 Result table template (fill with measurements; do not ship `TBD`)

| ID | RPS @ knee | p50 | p95 | p99 | p99.9 | Proxy CPU (cores) | RSS (MiB) | allocs/req | GC pause p99 | Redis ops/s |
|---|---|---|---|---|---|---|---|---|---|---|
| B0 | | | | | | n/a | n/a | n/a | n/a | n/a |
| B1 | | | | | | | | | | n/a |
| B2 | | | | | | | | | | n/a |
| B3 | | | | | | | | | | n/a |
| B4 | | | | | | | | | | n/a |
| B5 | | | | | | | | | | |
| B6 | | | | | | | | | | n/a |
| B7 | | | | | | | | | | |

**Derived columns to report and explain:** `proxy_overhead_p99 = p99(B1) − p99(B0)`; `redis_tax = p99(B5) − p99(B1)`; `fallback_ratio = RPS(B6)/RPS(B5)`.

**Hypotheses to test (and then confirm or refute in writing):**
- H1: B1 adds sub-millisecond p99 over B0 at 50% load.
- H2: B5 adds approximately one Redis RTT (sub-millisecond on a local bridge); B6 ≈ B4 (local GCRA ≈ free).
- H3: B2 vs B1 differs mainly in CPU, not latency, once connections are warm (keep-alive; handshake cost amortized). Test **cold connections** separately (handshakes/s).
- H4: B7 RSS is dominated by connection buffers, not by our data structures (local table = fixed 16 MiB).

### 3.3 Commands

```bash
# H1.1, constant throughput, coordinated-omission corrected
wrk2 -t4 -c256 -d150s -R ${RATE} --latency http://proxy:8080/ping       # first 30s discarded by post-processing

# H2 (TLS): note --rps is PER CONNECTION, so RATE / conns
h2load -D 120 -c 64 -m 10 -t 4 --rps=$((RATE/64)) https://proxy:8443/ping

# k6 scenario (see loadtest/k6/*.js): executor "constant-arrival-rate", preAllocatedVUs sized for no VU starvation
k6 run -e RATE=${RATE} -e DURATION=120s loadtest/k6/steady.js

# Redis script throughput / latency, independent of the proxy
redis-benchmark -n 500000 -c 50 -P 1 EVALSHA <gcra_sha> 1 "rl:{bench:key}" 10000 100000 1
redis-cli --latency-history -i 1

# Proxy profiles while under load
go tool pprof -http=:0 http://proxy-1:9102/debug/pprof/profile?seconds=30
go tool pprof -alloc_space http://proxy-1:9102/debug/pprof/heap
```

### 3.4 Microbenchmarks (`go test -bench . -benchmem -cpu 1,4,8`) and CI gate

| Benchmark | Target (hypothesis) | Allocs/op |
|---|---|---|
| `local.Table.Take` (1 goroutine, 100k keys) | ≤ 100 ns | 0 |
| `local.Table.Take` parallel (`RunParallel`, random keys) | ≥ 70% linear scaling to 8 cores | 0 |
| `adaptive.Limiter` `TryAcquire+Observe+Release` parallel | ≤ 100 ns | 0 |
| `breaker.Allow+Record` (Closed) | ≤ 60 ns | 0 |
| `breaker.State()` peek (Closed, and Open-with-cooldown-elapsed) | ≤ 30 ns | 0 |
| `upstream.Pool.Eligible` (16 backends) | ≤ 300 ns | 0 |
| `balancer.P2C.Pick` | ≤ 50 ns | 0 |
| Proxy pipeline S3–S6 with fake backend (`httptest`) | set after first measurement | record, then gate |

`make bench-gate`: `benchstat old.txt new.txt`; fail the build if any listed benchmark regresses > 10% in time **or** allocs/op increases.

---

## 4. Chaos experiments

Each experiment: **Steady-state hypothesis -> Injection -> Pass criteria -> What a failure means.** Scripts live in `test/chaos/` [DELEGATE]; each script exits non-zero if any pass criterion fails (queries Prometheus HTTP API). Run each **3 consecutive times**; flaky pass = fail.

**Common setup:** 2 proxies behind haproxy, 3 backends in `capacity` mode (`workers=32, service_ms=20` -> ≈1,600 rps/backend, ≈4,800 rps total), k6 `constant-arrival-rate` (open loop!), 100 s baseline before any injection, 120 s observation, 120 s recovery. Offered load per experiment is stated below.

Useful PromQL (saved verbatim in `deploy/prometheus/queries.md`, W4-02):
```promql
# p99 of successful requests (exclude shed/limited)
histogram_quantile(0.99, sum by (le) (rate(bulwark_http_request_duration_seconds_bucket{code_class="2xx"}[30s])))
# goodput
sum(rate(bulwark_http_requests_total{code_class="2xx"}[15s]))
# shed rate
sum(rate(bulwark_adaptive_shed_total[15s])) / sum(rate(bulwark_http_requests_total[15s]))
# limiter source mix
sum by (source) (rate(bulwark_ratelimit_decisions_total[15s]))
```

---

### E1 — Kill Redis mid-load

**Hypothesis:** Redis loss degrades limiter *accuracy* (per-instance limits) but not *availability* or latency.
**Load:** 3,000 rps over one rate-limit key; policy GCRA `rate: 2000/s, burst: 200`, `on_store_failure: local_fallback`, `limit_divisor: 2`. Expected steady allowed ≈ 2,000 rps, rest 429.
**Injection:** at T+100 s `docker kill redis` (SIGKILL). At T+220 s `docker start redis` (state is lost: no persistence).

**Pass criteria**
| # | Criterion |
|---|---|
| a | Zero 5xx from the limiter path during the entire run (`code_class="5xx"` increase ≈ 0; backends are healthy) |
| b | `bulwark_ratelimit_fallback_total` increments within 1 s of kill; `redis_breaker_state == 1` within 2 s |
| c | `proxy_overhead{stage="ratelimit"}` p99 ≤ 6 ms during the detection window; after breaker opens, ≤ baseline + 0.2 ms (**Redis is skipped, not timed out per request**) |
| d | During outage, allowed rate (2xx) ∈ [0.8, 1.25] × 2,000 rps (divisor 2, even LB) |
| e | After restart: `source="redis"` dominates again within `max_open_for + 5 s` (≤ 35 s); no 5xx; one-time burst ≤ `burst` (200) per active key |
| f | Variant: `fail_closed` policy returns **503 `limiter_unavailable`** (not 429) for that route only; `fail_open` returns 100% allowed |
| g | Local table memory flat: RSS delta < 2% during outage |

**A failure means:** (c) no breaker, or breaker thresholds too lax -> latency amplification; (a) errors leaking through the fallback path; (e) breaker stuck Open (the Open -> HalfOpen recovery path, covered by W2-01/W2-02 tests) or flapping.

---

### E2 — Backend slowdown (the headline experiment: adaptive load shedding)

**Hypothesis:** with the adaptive limiter, a backend slowdown causes **bounded latency for admitted requests and early shedding**; without it, latency grows with queue depth until timeouts.
**Load:** 3,000 rps constant, no rate-limit policy (isolate the adaptive layer), client timeout 5 s. Run each phase **twice**: `adaptive.algorithm: vegas_aimd` and the control run `adaptive.algorithm: none` (limit pinned at `max`).

**Phase A — capacity loss (the queueing case Vegas is designed for).** At T+100 s: `workers 32 -> 6` on all backends (capacity ≈ 300 rps/backend, ≈ 900 total; offered is 3.3× capacity).

| # | Pass criterion (adaptive ON) |
|---|---|
| A1 | Within 15 s of injection, `adaptive_limit` per backend converges to within [0.5×, 3×] of workers (6–18) |
| A2 | p99 of **2xx** after convergence ≤ 3× baseline p99 |
| A3 | Goodput ≥ 85% of reduced capacity (≥ 765 rps) |
| A4 | No proxy RSS growth > 10% (no queue exists in the proxy) |
| A5 | Control run (`none`): p99 of 2xx > 10× baseline **or** client timeouts > 20% (demonstrates the failure we prevent) |

**Phase B — service-time slowdown ×5 (latency spike).** After restoring workers, at T+100 s: `slowdown 1 -> 5` (`service_ms` effectively 100; capacity ≈ 320 rps/backend, ≈ 960 total).

| # | Pass criterion (adaptive ON) |
|---|---|
| B1 | p99 of 2xx ≤ 2× degraded service-time p99 (≈ ≤ 300 ms with default mock params; compute from your baseline) |
| B2 | Goodput ≥ 80% of degraded capacity (≥ 768 rps) within 20 s of injection (this exercises the **floor-reset**; the initial dip is expected, measure and report its depth and duration) |
| B3 | Shed responses are 503 with `Retry-After` and `X-Bulwark-Reason: no_capacity`; 0 client timeouts attributable to queueing |
| B4 | After removing the slowdown: `adaptive_limit` ≥ 90% of its pre-injection value within 60 s; shed rate ≤ 1% within 60 s |
| B5 | Control run (`none`): p99 > 5 s or timeouts > 50% |
| B6 | Breaker does **not** trip during B (shedding is not failure); `breaker_transitions_total` unchanged |

**A failure means:** A1/B1 not met -> decrease too slow / thresholds wrong (tune `backoff`, `alpha/beta`); B2 not met -> floor-reset not firing or increase too slow; B6 violated -> shed outcomes are leaking into breaker failures (classification bug); oscillation in the limit graph -> window too short or no `min_samples`.

---

### E3 — `SIGTERM` under active traffic

**Hypothesis:** a rolling restart is invisible to clients.
**Load:** 2,000 rps via haproxy over **both h1.1 and h2** clients; 5% of requests hit `/slow?ms=2000` so there are always long in-flight requests at the moment of the signal.
**Injection:** at T+60 s `docker kill -s SIGTERM proxy-1` (container's grace period 45 s). Observe 60 s. Restart it, repeat for proxy-2.

| # | Pass criterion |
|---|---|
| a | **Zero** failed requests (connection reset/refused, 5xx, truncated body) in the 60 s window (allow ≤ 0.01% only if you can attribute it to haproxy's check race and document it) |
| b | Every `/slow` request in flight at SIGTERM completes with 200 and a full body |
| c | `/readyz` returns 503 **before** the listener closes (log timestamps: `readiness_off` < `listener_closed` by ≈ `pre_stop`) |
| d | h2 clients receive GOAWAY and complete in-flight streams; h1.1 responses during drain carry `Connection: close` |
| e | Process exits 0 within `pre_stop + drain` (≤ 35 s); `bulwark_shutdown_forced_total == 0` |
| f | Negative variant: 60 s requests with `drain: 30s` -> forced close logged, `shutdown_forced_total == 1`, process still exits cleanly |
| g | Second SIGTERM during drain -> immediate exit 1 |
| h | OTel spans for drained requests are flushed (visible in Jaeger) |

**A failure means:** (a) `pre_stop` shorter than LB detection time, or `Shutdown` not called; (e) leaked goroutine/connection blocks drain; (h) tracer provider shut down before the server drained (ordering bug).

---

### E4 — Redis link jitter (Toxiproxy)

**Hypothesis:** a noisy Redis link neither flaps the Redis breaker nor pushes limiter latency past the 5 ms cap; availability is unaffected.
**Load:** 3,000 rps, GCRA policy as in E1.
**Injection:** at T+100 s add toxic `latency` 8 ms ± 4 ms (jitter) on `toxiproxy:16379`; remove at T+220 s. (Most calls now exceed the 5 ms deadline, so this exercises timeout accounting, the breaker's hysteresis, and recovery.)

| # | Pass criterion |
|---|---|
| a | No 5xx; `fallback_total{reason="timeout"}` increases |
| b | `breaker_transitions_total` for the Redis breaker ≤ 4 per minute (hysteresis works: exponential cooldown, 1 probe at a time) |
| c | `proxy_overhead{stage="ratelimit"}` p99 ≤ 6 ms (this also proves `PoolTimeout`/ctx deadline cap pool waits, not just socket I/O) |
| d | After toxic removal, `source="redis"` returns within 35 s |

**A failure means:** (b) no hysteresis, so flapping amplifies latency; (c) a deadline is missing somewhere on the Redis path (ctx deadline, `ReadTimeout`/`WriteTimeout`, or `PoolTimeout`); (d) breaker stuck Open.

---

### Bonus experiments (Post-v1 stretch; not part of `make chaos-all`)
- **E4b backend-link jitter** (former E4 phase 2): add `latency` 30 ms ± 20 ms to all backend links via Toxiproxy (network latency, no capacity change). Expect goodput ≥ 90% of offered within 20 s, shed ≤ 5%, `adaptive_limit` coefficient of variation < 0.3, breaker stays Closed. Needs backends routed through Toxiproxy.
- **E5 retry storm:** clients retry immediately on 503. Verify jittered `Retry-After` desynchronizes them and shed path CPU stays < 2× normal.
- **E6 backend crash:** `POST /admin/crash` on one backend under load. Breaker opens within ~1 s, ≤ N in-flight 502s, traffic shifts, backend returns -> probe -> Closed.
- **E7 hot key:** 90% of traffic on one Redis key; measure Redis CPU saturation and the effect of key-splitting.

---

## 5. Reporting rules (README)

For every experiment publish: a **Prometheus graph** (limit, shed rate, p99 2xx, breaker state on one time axis: either a screenshot of the Prometheus UI Graph tab using the saved queries in `deploy/prometheus/queries.md`, or a chart plotted from the CSV that each chaos script exports via the Prometheus `query_range` API), the **raw k6/wrk2 JSON**, the **commit SHA**, and a 3-line "what surprised me / what I changed". A chaos result you fixed a bug for is *worth more* in an interview than a first-try pass: write the bug up (`docs/FINDINGS.md`).
