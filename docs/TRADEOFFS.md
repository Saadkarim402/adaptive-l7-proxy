# TRADEOFFS — Architecture Decision Records (interview prep)

Format: **Context -> Decision -> Rejected alternatives -> Trade-offs**, then **If pressed** (the follow-up an interviewer will actually ask).
Numbers marked *(hypothesis)* are to be replaced by your own measurements from `BENCHMARKS_AND_CHAOS.md`. Never quote a number in an interview that you did not measure or cannot derive.

---

## ADR-1: GCRA vs Token Bucket vs Sliding Window (Log / Counter)

**Context.** We need per-key rate limiting that (a) allows a controlled burst, (b) returns an accurate `Retry-After`, (c) uses tiny state because we hold one entry per client key in Redis and in the local fallback, and (d) executes as one atomic Redis script.

| Algorithm | State per key | Burst control | Accuracy | `Retry-After` | Notes |
|---|---|---|---|---|---|
| Fixed window counter | 1 int | none | up to **2x burst at window boundary** | coarse | rejected |
| Sliding window **log** | O(limit) timestamps (ZSET) | n/a | exact | exact | memory and `ZREMRANGEBYSCORE` cost scale with limit |
| Sliding window **counter** | 3 fields | burst = limit | approximate (assumes uniform prev window) | hint | "N per minute" product semantics |
| Token bucket | 2 fields (tokens, ts) | explicit | exact | computed | float refill math; drift/rounding |
| **GCRA** | **1 int64 (TAT)** | explicit (`tau = T x burst`) | exact | **exact, trivial** | no refill math, no timers |

**Decision.** **GCRA is the only algorithm implemented in v1.** The `Algorithm` / `Program` / `Registry` Strategy interfaces are kept so the extension point is real and demonstrable (new algorithm = one new file + one `Register` line; recipe in `LLD_AND_REPO_STRUCTURE.md` §4), but Token Bucket and Sliding Window Counter are analysed here rather than built: they are Post-v1 stretch (reference Lua in LLD §5.2/§5.3). "N per window" is a legitimate product requirement; v1 expresses it in GCRA as `rate: N, period: window, burst: N`, which is the same sustained rate with explicit burst control (and without the weighted-estimate approximation).

**Rejected.** Fixed window (boundary burst). Sliding log (O(limit) memory per key kills the memory story; fine for tiny limits, bad for 10k/min). Leaky-bucket-as-queue (adds queueing latency; we shed, we don't queue).

**Trade-offs.**
- GCRA is less intuitive to explain: be ready to whiteboard it (see worked example in LLD §5.1). For unit-cost requests it makes **identical accept/reject decisions** to a token bucket with capacity=`burst` and refill=`1/T`; it is the "virtual scheduling" form of the same thing.
- One int64 of state is what makes the **local fallback table 16 bytes per key** (ADR-6). Token bucket needs 2 words; SWC needs 3. Shipping one algorithm also means **one** Lua script and **one** local-vs-Redis parity test to verify instead of three.
- The SWC approximation error is real but small in practice (Cloudflare's published analysis of the technique reports tiny misclassification rates; verify before quoting).
- Changing `rate`/`burst` on live keys: existing TATs were computed with the old `T`; the effect is transient (bounded by `tau`). Document, don't hide.

**If pressed:** *"Is GCRA just a token bucket?"* Behaviorally equivalent for unit cost; stores "when would the bucket be full again" instead of "how many tokens now", so there is nothing to refill and `Retry-After` falls out of one subtraction. *"Why not the sliding log, it's exact?"* Memory O(limit) per key and Lua cost grows with the window population; exactness isn't worth it for a limiter whose inputs (client keys) are already approximate.

---

## ADR-2: Atomic Redis Lua vs Local Quota Batching vs Gossip

**Context.** N proxy instances must enforce one global limit per key. Naive `GET -> compute -> SET` from two proxies is a TOCTOU race: both read 9/10, both allow, final count 11.

| Option | Accuracy | Latency added | Redis load | Failure behavior | Overshoot bound |
|---|---|---|---|---|---|
| **A. Atomic Lua per request** | exact | 1 Redis RTT (~sub-ms intra-AZ *(hypothesis)*) | 1 op/request | needs Redis (we add fallback) | 0 |
| B. Local quota batching / leasing | approximate | ~0 on hit | 1 op per *lease* | works through short Redis blips | <= N x lease size |
| C. Gossip / CRDT counters | eventual | 0 | none | no SPOF, partition tolerant | ~ gossip interval x rate x N; O(N^2) messaging |
| D. `WATCH/MULTI` or Redis `INCR` + separate `EXPIRE` | racy or retry loops | multiple RTT | high under contention | | n/a |

**Decision.** **A is the primary path.** It gives exact global enforcement with a one-line atomicity argument (a Lua script is a single command on Redis's single thread; nothing interleaves). **B is a documented stretch** implemented as a `Limiter` *decorator* (OCP demo) for hot keys.

**Rejected.** C: convergence delay means bursts leak across nodes; operational complexity (membership, anti-entropy) is wildly out of proportion for a 5-week project. D: reintroduces the race or O(retries).

**Trade-offs.**
- Redis is on the request path: we pay an RTT and take a dependency. Mitigated by 5 ms deadline + breaker + local fallback (ADR-3).
- **Hot key = single-core bottleneck** (one Redis thread owns a key). Mitigation: split a hot tenant into `k` sub-keys each with `rate/k` (costs a little accuracy), or lease (B).
- Redis Cluster works because every script touches exactly one key (hash-tagged).
- A timed-out call may have *executed*; the fallback then charges again. Over-counting is the safe direction.

**If pressed:** *"How many RPS can one Redis handle?"* Measure it: B5 in the benchmark matrix reports Redis ops/s and CPU. Reason from first principles: single-threaded command execution, so throughput ≈ 1 / (script exec time + I/O); scale out by sharding keys across Cluster nodes. *"Why not INCR with EXPIRE?"* Fixed window only, and `INCR`+`EXPIRE` is two commands (crash between them leaves an immortal key) unless scripted anyway.

---

## ADR-3: Fail-Open vs Fail-Closed vs Local Fallback when Redis fails

**Context.** The limiter's backing store is a dependency that will fail. What should the proxy do — and what must it *never* do?

| Policy | Availability | Protection | Typical use |
|---|---|---|---|
| Fail-open | max | none during outage | low-risk reads; internal traffic |
| Fail-closed | **hurts** (self-inflicted outage) | max | endpoints where overshoot costs money or safety (SMS send, password reset) |
| **Local fallback** (default) | high | approximate: per-instance limits | most public endpoints |
| Block/wait for Redis | none | n/a | **never**: converts a dependency blip into a latency incident |

**Decision.** Per-policy `on_store_failure` ∈ {`local_fallback` (default), `fail_open`, `fail_closed`}.
Detection = per-call deadline **5 ms** + a **Redis breaker** (5 consecutive failures or ≥50% over 2 s with ≥20 calls) so that when Redis is down we stop paying 5 ms per request. The 5 ms is enforced by a `context.WithTimeout` in `Resilient.Allow` *and* go-redis `Read/Write/PoolTimeout = 5 ms` (go-redis defaults `PoolTimeout` to `ReadTimeout + 1s`, so without both, pool contention alone could blow the cap). Fallback uses the sharded local table with `limit = rate / limit_divisor` (divisor ≈ expected instance count), where `limit_divisor` is a constructor argument of `local.Limiter` so every fallback decision applies it. `fail_closed` returns **503 `limiter_unavailable`**, not 429, because it is not the client's fault. A bulkhead (512) fails fast to fallback instead of queueing on Redis.

**Rejected.** Single global fail-open/closed switch (different endpoints have different blast radius). Retrying Redis (amplifies load on a sick Redis, double-charges). Gossiping local counts during outage (complexity).

**Trade-offs.**
- During an outage the global limit is only *approximately* enforced: with N instances and divisor = N and perfectly even load-balancing you get ≈ the global rate; with skewed LB you under/over-enforce. Documented; dynamic membership (heartbeat keys, DNS) is future work.
- Flapping risk: exponential cooldown (1 s -> 30 s) + ±20% jitter + 1 probe at a time gives hysteresis and prevents synchronized flip-back.
- Redis restart without persistence => all buckets full (one burst of up to `burst` per active key). Accepted and bounded; say it before they ask.

**If pressed:** *"Redis is slow, not down — what happens?"* Slow calls hit the 5 ms deadline and count as failures; the breaker opens; once open, there's zero added latency. *"Why a separate breaker for Redis?"* Different failure domain and thresholds from backends; shared logic, separate instance and config. *"Fail-open sounds dangerous."* It is, per-policy; that's why it's opt-in and why the default is local fallback.

---

## ADR-4: Adaptive Concurrency Limiting (Vegas + AIMD) vs Static Rate Limits

**Context.** We must protect backends from overload and prevent cascading failure when a backend slows down, without hand-tuned per-backend RPS numbers.

**Why static RPS fails.** By **Little's Law**, `L = λ × W` (concurrency = throughput × latency). If a backend's latency `W` rises 5x (GC pause, noisy neighbor, slow dependency) and the proxy keeps admitting the same `λ`, in-flight concurrency rises 5x -> queues grow -> timeouts -> retries -> collapse. A fixed RPS cap is an **open-loop** control: it can't see capacity changing. Capacity also varies with request mix and deploys, so any static number is wrong somewhere.

**Decision.** A per-backend **closed-loop concurrency limit** (a cap on in-flight requests, the quantity that actually queues), driven by two signals:
- **Delay signal (TCP Vegas):** estimate queue depth from latency inflation.
  - Little: observed in-flight `L = λ·RTT`; no-queue in-flight `L0 = λ·minRTT`.
  - Estimated queue = `L − L0 = L × (1 − minRTT / RTT)`.
  - If queue < alpha (≈3·log10 L): increase; if > beta (≈6·log10 L): decrease; else hold.
- **Loss signal (AIMD):** timeout / 503 / 504 / conn-reset => multiplicative decrease (×0.9). Gentle additive growth otherwise. AIMD is what gives multiple independent proxies **convergent fairness** without coordination.
- **Shedding, not queueing:** at the limit we reject immediately (503 + jittered `Retry-After`). The proxy holds *zero* queued requests, so it can't add queueing latency or hold memory.

Implementation choices that matter:
- **Data plane vs control plane split.** Per request: one CAS and one atomic histogram add. A single goroutine per backend runs the update at 4 Hz. No lock on the hot path.
- **Windowed p50, not per-sample**, fed into the algorithm; minimum sample count; "app-limited" guard (don't grow unless `maxInflight >= limit/2`). **Asymmetric like TCP:** decreases apply immediately (additive when queue is building, x0.9 on loss or severe queueing), increases are additive (+max(1, log10 L) per 250 ms window).
- **RTT = time-to-first-byte**, permit held until body completes. Body time depends on the *client's* download speed, which says nothing about backend health.
- **min-RTT ring (60 s) with a drift guard** so a long overload can't teach the limiter that "slow" is normal, plus a **floor-reset** (see the first limitation below).

**Rejected.**
| Alternative | Why not |
|---|---|
| Static RPS limit per backend | open-loop; wrong whenever capacity changes |
| Static concurrency limit | right quantity, but needs per-backend tuning and goes stale |
| CoDel-style bounded queue | good, but adds queue memory + latency; shedding is simpler to reason about |
| PID controller | needs a setpoint (target latency) that we don't have; Vegas derives it from min-RTT |
| Gradient2 / BBR-style probing | more moving parts; ProbeRTT deliberately shrinks capacity periodically (visible 503s). Listed as stretch |

**Trade-offs / known limitations (own these).**
- **The central weakness: service-time increase vs queueing is indistinguishable from the proxy's side.** If a backend's service time genuinely goes 20 ms -> 100 ms with no queue, RTT/min-RTT still says "queue building" and the limit shrinks, which sheds load that the backend could have served. Mitigation: **floor-reset**: when the limit is pinned at `min` for 8 consecutive windows (2 s) with zero drops, our own in-flight cannot be causing the latency, so adopt the current RTT as the new baseline and let the limit regrow. Cost: a bounded goodput dip of several seconds on a real slowdown (measured in chaos E2 Phase B; report it honestly in the README). Production systems (e.g., Gradient-style limiters) address the same problem with a slowly-adapting long-term baseline.
- **Noise sensitivity:** mitigated by windowed p50, `min_samples`, and the app-limited guard; validated by the simulator's pure-noise scenario (±40% RTT jitter, W3-02 scenario 3) and watched in E2. A real-network backend-link jitter chaos run (former E4 phase 2) is Post-v1.
- **Heterogeneous request cost:** if one backend serves fast and slow endpoints, min-RTT is dominated by the fast ones and slow ones look "queued". Mitigation: separate pools/limiters per route class (config), or `adaptive.scope: backend_route` (stretch).
- **Cold start:** starts at `initial` (20) and grows additively; acts as natural slow-start.
- **Per-instance limits:** each proxy sees only its share; the global effect emerges via AIMD fairness rather than being enforced. Convergence takes seconds, not milliseconds.
- **Streaming/long-poll endpoints:** TTFB is meaningless there; exclude via route config.
- This is **load shedding, not rate limiting**: it doesn't enforce fairness between clients. That's the distributed rate limiter's job. The two compose: rate limiter = *policy* (who may), adaptive limiter = *capacity* (how much the backend can take).

**If pressed:** *"Derive the queue estimate."* (Little's Law above, 30 seconds.) *"Why concurrency and not RPS?"* Concurrency is the variable that grows without bound when latency rises; RPS isn't. *"What breaks it?"* Bimodal latency, tiny sample windows, and shared downstream bottlenecks (all backends slow because one DB is slow: shrinking per-backend limits sheds load, which is correct but doesn't fix the root cause).

---

## ADR-5: Clock skew across distributed proxy nodes

**Context.** Rate limiting is inherently about time. If each proxy computes `now` from its own wall clock, skew between nodes (ms to seconds, plus NTP steps) lets one node's idea of "refilled" disagree with another's.

**Decision.** **Exactly one wall clock participates in correctness: Redis's, read inside the Lua script via `TIME`.** Proxies never send timestamps for limiting decisions.
- All proxy-side timing (RTT, breaker windows, adaptive windows, local-fallback TAT) uses the **monotonic** clock (`time.Since` semantics), which is immune to wall-clock steps and irrelevant across nodes.
- `Retry-After` / `RateLimit-Reset` are **relative durations**, never absolute timestamps, so client clocks don't matter.

**Rejected.**
| Alternative | Why not |
|---|---|
| Client-supplied `now` (proxy clock) | skew directly becomes over/under-admission |
| NTP discipline alone | reduces but never eliminates skew; steps happen |
| Hybrid logical clocks / vector clocks | solves ordering of events; we need a shared *rate reference*, not causality |
| Leader-assigned time | new SPOF for no benefit; Redis already is the shared authority |

**Residual risks (and how they're bounded).**
1. **Redis clock steps** (NTP step, VM migration) or **failover to a replica with a different clock** => TAT discontinuity. Forward step: keys look expired -> one-time burst. Backward step: TATs in the "future" -> over-throttling. **Sanity clamp in the script** (`tat <= now + tau`) bounds over-throttling to at most `tau` (the configured burst window), because a legitimately written TAT can never exceed `now + tau`.
2. Span/log timestamps across nodes can look misordered: observability only, not correctness. Run chrony.
3. Local fallback is per-instance and monotonic, so it has no skew problem by construction.

**If pressed:** *"What if Redis time jumps?"* Clamp bounds the damage to one burst window; alert on `redis_time` vs wall offset. *"Why not trust NTP?"* Because "synchronized to within X ms" is a statistical claim and the failure (a step) is exactly when you'd be unprotected; a single time authority makes the question moot.

---

## ADR-6: Preventing unbounded memory in the local fallback (sharding + TTL eviction)

**Context.** The fallback runs when Redis is down, which is also when attackers or bad clients may be hitting us. Key cardinality is attacker-controlled (rotating IPv6 addresses, random API keys). A normal `map[string]state` grows without bound, never shrinks in Go, and produces GC scan work proportional to its size.

**Decision.** A **fixed-size, pointer-free, sharded, open-addressed table** of 16-byte slots `{key uint64, tat int64}`.
- **Sharding:** 64 shards (`hash & 63`), each with its own mutex, padded to a cache line. Critical section ≈ tens of ns => negligible contention. Sharding bounds contention; a single global lock would serialize every request.
- **Hashed keys:** store a 64-bit `hash/maphash` (random per-process seed => hash-flooding resistant) instead of the string. 8 B/key instead of ~32+ B + header. Collision probability at 1M keys ≈ n²/2^65 ≈ 3×10⁻⁸ *(derive on the whiteboard)*; a collision merely makes two clients share a bucket.
- **TTL eviction is free:** for GCRA, a slot with `tat <= now` is *semantically identical to an empty slot* (bucket is full). Expired entries are reclaimed lazily on the next probe that needs space. **No sweeper goroutine, no timers, no TTL heap.**
- **Hard memory bound:** `slots × 16 B` (default 2^20 slots = **16 MiB**), allocated once. Pointer-free slices are **not scanned by the GC**, so heap size doesn't tax GC.
- **Eviction when the probe window (8 slots) has no reusable slot:** evict the slot with the **smallest TAT**. Rationale: smallest TAT = closest to "bucket full again" = forgetting it costs the least enforcement. Actively throttled keys have the *largest* TATs, so a unique-key flood evicts the idle/near-empty entries first and **cannot evict the abusers it is trying to hide**.

**Rejected.**
| Alternative | Why not |
|---|---|
| `sync.Map` | unbounded, no eviction, bad for write-heavy |
| `map` + one global `Mutex` | contention, unbounded, no shrink |
| Per-shard `map` + LRU linked list | ~150 B/entry, pointer-heavy (GC scans it), allocation per insert, still needs a sweeper |
| TTL min-heap | extra O(log n) and a goroutine; GCRA already encodes expiry in the value |
| Third-party cache (ristretto/otter) | hides the interesting design behind a dependency; harder to defend line-by-line |
| Reject new keys when full | lets an attacker lock out legitimate new clients (DoS) |

**Trade-offs (own these).**
- **Capacity is not "slots":** with probe length 8 and random hashing, P(all 8 probed slots live) ≈ α⁸ at occupancy α (≈0.4% at 50%, ≈6% at 70%). Size the table at **~2x expected live keys**.
- **Eviction = forgetting = that key gets a full bucket.** Bounded, observable (`local_evictions_total`), and biased toward harmless victims, but not zero. State it plainly.
- The local limiter is **GCRA-only**, and so is the only v1 Redis algorithm, so local and Redis decisions are the same math (verified by the parity test). Post-v1 algorithms would map via `Policy.ToGCRA` (token bucket exact; sliding window approximated as GCRA with `burst = rate`). `limit_divisor` is applied inside `local.Limiter` via `ToGCRA(divisor)`.
- Go maps never shrink; a fixed table has no such pathology.

**If pressed:** *"How do you know it's bounded?"* Allocation happens once in the constructor; no code path appends; a test fires 50M unique keys and asserts `runtime.MemStats` delta ≈ 0 and RSS flat. *"What if the attacker targets one shard?"* Hash seed is random per process, so they can't aim.

---

## ADR-7: Go `net/http` + netpoller vs C++ `epoll` / `io_uring`

**Context.** Which runtime gives the best defensible result in a 5-week sprint, and what would the main systems-language alternative (C++ on `epoll` / `io_uring`) look like?

**Decision.** **Go (1.25+).** The deciding factors are delivery risk and correctness tooling, not raw speed.

| Dimension | Go | C++ (epoll / io_uring) |
|---|---|---|
| HTTP/1.1 + **HTTP/2 + TLS 1.2/1.3** | stdlib, production-grade, security-patched (e.g., h2 rapid-reset fixed; stay current) | assemble yourself: OpenSSL/BoringSSL memory-BIO state machines, nghttp2 (HPACK, flow control), Boost.Beast/Asio |
| Concurrency model | goroutine per connection on an M:N scheduler; netpoller = **edge-triggered epoll** under the hood | event loop / thread-per-core, `SO_REUSEPORT`, hand-written state machines |
| Race detection | `go test -race` | ThreadSanitizer (works, but more setup) |
| Memory safety | yes | manual; ASan/UBSan needed |
| Tail latency | GC (concurrent, typically sub-ms pauses; allocation rate drives assist cost and p99.9) | deterministic; arenas/pools; no GC |
| Per-connection memory | goroutine stack (2 KB min, grows) + `crypto/tls` buffers: budget tens of KB/conn *(measure)* | can be a few KB with careful buffers |
| Syscall overhead | one `read`/`write` per op via netpoller | io_uring batches submissions/completions; fewer syscalls; registered buffers; multishot accept |
| Observability ecosystem | Prometheus + OTel SDKs first-class | available, more glue |
| Time to a correct, tested system | weeks | months |

**Rejected.** C++ with `epoll`: you'd spend the sprint on TLS/HTTP/2 plumbing instead of the interesting parts (limiters, adaptive control, failure handling). C++ with `io_uring`: kernel-version sensitive (feature set varies by kernel), and **many container runtimes' default seccomp profiles block it**; it also has a significant security-hardening history, so it's non-trivial to deploy in locked-down environments.

**Trade-offs (own these).**
- Go's GC adds p99.9 variance. Mitigations in-design: pointer-free fixed table, pre-resolved metric handles, `ReverseProxy` buffer pooling, `GOMEMLIMIT`, allocation audit (W5-01), reporting `runtime/metrics` GC pause p99 in the benchmark matrix.
- You can't pin goroutines to cores or control memory layout; for a proxy whose time is dominated by network I/O and a Redis RTT, that rarely dominates.
- A network-hop-bound L7 proxy with TLS rarely benefits from `splice`/zero-copy (not applicable once TLS terminates and headers are rewritten).

**"How would you build it in C++?" (30-second answer to have ready).**
Thread-per-core, each with its own `io_uring` (or `epoll` ET) loop and `SO_REUSEPORT` listener; connection state machines in arena-allocated structs; TLS via BoringSSL memory BIOs; nghttp2 for HTTP/2; upstream connection pools per thread (no cross-thread sharing); `std::atomic` with explicit memory orders for the adaptive limit and breaker (relaxed for counters, acquire/release for state transitions); cache-line aligned shards (`alignas(64)`); `-fsanitize=thread` in CI. This is essentially Envoy/HAProxy's architecture; I chose Go to spend the sprint on the *system* rather than the *plumbing*.

**If pressed:** *"Isn't goroutine-per-connection wasteful?"* At proxy scale (10^4 connections) it's affordable; at 10^6 you'd move to an event-driven design. *"Does Go's netpoller use epoll?"* Yes, edge-triggered epoll; a goroutine blocked on a socket is parked and the P runs others; blocking syscalls trigger P handoff.
