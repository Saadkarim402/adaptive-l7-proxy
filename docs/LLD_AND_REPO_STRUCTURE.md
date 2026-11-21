# LLD AND REPO STRUCTURE — Bulwark

> Go 1.25+. Module: `github.com/<you>/bulwark`. Stage IDs (S1–S7) refer to `ARCHITECTURE.md`.
> Code below is the **contract**. Bodies are pseudocode/skeleton; you write the bodies of everything tagged BUILD in `ANTIGRAVITY_BUILD_PLAN.md`.

---

## 1. Directory tree

```
bulwark/
├── cmd/
│   ├── bulwark/main.go              # wiring only: parse flags, app.Run(). <80 lines.
│   └── mockbackend/main.go          # configurable upstream for tests/chaos        [DELEGATE]
├── internal/
│   ├── app/                         # composition root + lifecycle
│   │   ├── wire.go                  # builds the object graph; the ONLY place that names concrete types
│   │   ├── run.go                   # Run(ctx): start, signal handling
│   │   └── shutdown.go              # drain state machine (ARCHITECTURE §7)         [BUILD]
│   ├── config/                      # YAML schema, strict decode, validation, Snapshot compile   [DELEGATE]
│   ├── server/                      # S1: dual-stack listeners, TLS, http.Server tuning, admin server
│   ├── proxy/                       # S2-S7 orchestration
│   │   ├── handler.go               # explicit stage pipeline (S3..S7)             [BUILD]
│   │   ├── forward.go               # per-backend ReverseProxy, trackedBody, flight [BUILD]
│   │   ├── classify.go              # outcome classification table (ARCH §1.3)
│   │   └── respond.go               # 429/503/502/504 writers, RateLimit-* headers
│   ├── middleware/                  # cross-cutting http decorators
│   │   ├── recover.go  requestid.go  accesslog.go  tracing.go
│   ├── ratelimit/                   # PURE: stdlib + internal/clock only
│   │   ├── limiter.go               # Limiter, Request, Decision, Source
│   │   ├── policy.go                # Policy, FailureMode, compile -> GCRA params
│   │   ├── algorithm.go             # Algorithm, Program, Script, Registry
│   │   ├── gcra.go                  # GCRA Program impl (+embedded Lua). v1 ships GCRA ONLY
│   │   ├── scripts/gcra.lua         # go:embed
│   │   ├── redislimiter.go          # RedisLimiter over ScriptRunner
│   │   ├── resilient.go             # Decorator: bulkhead + breaker + deadline + failure policy  [BUILD]
│   │   ├── keyextract.go            # ip(/32,/64) | header | route
│   │   └── local/
│   │       ├── table.go             # pointer-free sharded open-addressed GCRA table [BUILD]
│   │       └── limiter.go           # LocalLimiter implements ratelimit.Limiter; takes limit_divisor in its constructor
│   ├── ratelimit/redisstore/        # ADAPTER: go-redis v9 -> ratelimit.ScriptRunner  [DELEGATE]
│   ├── adaptive/                    # PURE: stdlib + internal/clock only
│   │   ├── limiter.go               # Limiter (data plane) + control loop            [BUILD]
│   │   ├── algorithm.go             # Algorithm interface, Sample, Outcome
│   │   ├── aimd.go  vegas.go  minrtt.go                                              [BUILD]
│   │   └── histogram.go             # lock-free log-bucket histogram
│   ├── balancer/                    # PURE: no project imports
│   │   ├── balancer.go              # Balancer, View, Mask
│   │   ├── roundrobin.go  p2c.go
│   ├── breaker/                     # PURE: stdlib + internal/clock only            [BUILD]
│   │   ├── breaker.go  state.go  window.go
│   ├── upstream/                    # Backend, Pool, Eligible/Admit, transport factory, health
│   │   ├── backend.go  pool.go  transport.go
│   │   └── health/checker.go        # active health checks
│   ├── telemetry/                   # implements Observer interfaces from core pkgs
│   │   ├── metrics/                 # Prometheus registry, pre-resolved handles       [DELEGATE]
│   │   ├── tracing/                 # OTel provider, OTLP exporter, span helpers     [DELEGATE]
│   │   └── logging/                 # slog setup
│   └── clock/                       # Clock interface, real + fake
├── test/
│   ├── integration/                 # //go:build integration  (real Redis via compose/testcontainers)
│   ├── adaptivesim/                 # discrete-event M/M/c simulator + virtual clock [DELEGATE]
│   └── chaos/                       # E1-E4 scripts (see BENCHMARKS_AND_CHAOS.md)    [DELEGATE]
├── deploy/
│   ├── docker-compose.yml  haproxy/  prometheus/  toxiproxy/
├── loadtest/                        # k6 scripts, h2load/wrk2 wrappers               [DELEGATE]
├── configs/bulwark.example.yaml
├── docs/                            # the 5 documents
├── Makefile  Dockerfile  .golangci.yml  go.mod
```

Why `internal/`: nothing here is a public API; `internal` makes the compiler enforce that. Why many small packages: each *core* package (`ratelimit`, `adaptive`, `balancer`, `breaker`) is independently testable and independently explainable in an interview.

---

## 2. Dependency rules (enforced by `depguard` in CI)

```
 cmd/bulwark -> app -> { server, proxy, config, telemetry/*, ratelimit/redisstore, ... }   (concrete wiring)

 proxy      -> upstream, ratelimit(iface), middleware, config(Snapshot)
 upstream   -> balancer, breaker, adaptive
 ratelimit, adaptive, breaker, balancer   -> stdlib + internal/clock ONLY
 ratelimit/redisstore -> ratelimit + go-redis        (the only package that imports go-redis)
 telemetry/*          -> core packages' Observer ifaces + prometheus/otel
```

**Rule:** core algorithm packages never import Prometheus, OTel, go-redis, or `net/http`. They expose small `Observer` interfaces; `telemetry` implements them (Dependency Inversion). This is what lets you answer "how do you unit-test GCRA without Redis or a network?" with "it never knew about either".

**Dependency allowlist:** stdlib; `github.com/redis/go-redis/v9`; `github.com/prometheus/client_golang`; OpenTelemetry (`otel`, `otel/sdk`, `otlptracegrpc`, `otelhttp`); `gopkg.in/yaml.v3`; **test-only:** `miniredis/v2`, `go.uber.org/goleak`. No `golang.org/x/net/http2` (v1 has no `h2c`; `https` upstream HTTP/2 comes from the stdlib `http.Transport`). Anything else requires approval.

---

## 3. Key contracts

### 3.1 Clock (`internal/clock`)

```go
type Clock interface {
    // NowNano is a MONOTONIC reading in ns (not wall clock). All local durations/TAT use it.
    NowNano() int64
}
type Real struct{ start time.Time }                 // NowNano = time.Since(start).Nanoseconds()
type Fake struct{ ns atomic.Int64 }                 // Advance(d); deterministic tests, no time.Sleep
```

### 3.2 Rate limiter (`internal/ratelimit`)

```go
type Source uint8
const (SourceRedis Source = iota; SourceLocal; SourceFailOpen; SourceFailClosed)

type Decision struct {
    Allowed    bool
    Limit      int64
    Remaining  int64
    RetryAfter time.Duration // 0 when Allowed
    ResetAfter time.Duration
    Source     Source
}

type Request struct {
    Policy *Policy // resolved at config compile time (no map lookup on hot path)
    Key    string  // subject, e.g. "203.0.113.7" or "apikey:abc"
    Cost   int64   // >=1; validated cost <= burst at config time
}

// Limiter is the Strategy that stages S5 depends on. Implementations: RedisLimiter, local.Limiter,
// Resilient (decorator), and telemetry decorators.
type Limiter interface {
    Allow(ctx context.Context, r Request) (Decision, error)
}
// CONTRACT: Resilient.Allow is a TOTAL function: it never returns a non-nil error.
// Primary/fallback limiters may return errors; Resilient converts them to Decisions per policy.
```

**Policy**

```go
type FailureMode uint8
const (LocalFallback FailureMode = iota; FailOpen; FailClosed)

type Policy struct {
    Name           string
    Algorithm      Algorithm     // resolved from Registry at compile time
    Rate           int64         // events per Period
    Period         time.Duration
    Burst          int64         // GCRA burst (count). v1 has GCRA only
    KeyBy          KeySpec
    OnStoreFailure FailureMode
    RedisTimeout   time.Duration // default 5ms
}

// ToGCRA maps a policy to GCRA params (used by the local fallback; the Redis Program derives the same
// values in microseconds). `divisor` is limit_divisor: the fallback enforces this instance's share of the rate.
//   T   = Period / (Rate / divisor) = Period*divisor / Rate    (emission interval; divisor = 1 => global rate)
//   tau = T * Burst                                            (burst COUNT unchanged; tolerance in time scales with T)
// Validate T*Burst < 2^62 at config time, using the configured limit_divisor.
// Post-v1 algorithms map the same way (sliding_window: Burst := Rate); see ADR-1 / ADR-6.
func (p *Policy) ToGCRA(divisor int) (T, tau int64)  // divisor >= 1; local.Limiter passes its own, Redis path uses 1
```

**Algorithm = Strategy for the distributed path; zero edits to proxy core to add one.**

```go
type Algorithm interface {
    Name() string
    Program() Program
}

// Program describes how to run one algorithm as a single atomic Redis script.
type Program interface {
    Script() Script                        // {Source string; SHA string}  (embedded Lua)
    Keys(r Request) []string               // exactly ONE key: "rl:{<policy>:<subject>}" (hash tag => same slot)
    Args(p *Policy, cost int64) []any
    // Uniform return contract for ALL algorithms: []int64{allowed(0/1), remaining, retry_after_us, reset_after_us}
    Decode(p *Policy, raw []int64) (Decision, error)
}

type Script struct{ Source, SHA string }

// ScriptRunner is the port. go-redis adapter lives in ratelimit/redisstore; tests use a fake.
type ScriptRunner interface {
    Run(ctx context.Context, s Script, keys []string, args ...any) ([]int64, error)
    // adapter handles EVALSHA -> NOSCRIPT -> SCRIPT LOAD -> retry-once internally
}

type Registry struct{ byName map[string]Algorithm } // built once at startup; read-only after
func (r *Registry) Register(a Algorithm)
func (r *Registry) Get(name string) (Algorithm, bool)
```
v1: `app/wire.go` registers `ratelimit.GCRA{}` **only**; config validation rejects any other `algorithm` value with a field-path error. The interfaces above are the extension point (recipe in §4); they are deliberately kept so OCP is demonstrated even though only one implementation ships.

**RedisLimiter (leaf):**

```go
type RedisLimiter struct{ run ScriptRunner }

func (l *RedisLimiter) Allow(ctx context.Context, r Request) (Decision, error) {
    prog := r.Policy.Algorithm.Program()
    raw, err := l.run.Run(ctx, prog.Script(), prog.Keys(r), prog.Args(r.Policy, r.Cost)...)
    if err != nil { return Decision{}, err }
    d, err := prog.Decode(r.Policy, raw)
    d.Source = SourceRedis
    return d, err
}
```

**Resilient (Decorator: bulkhead -> breaker -> deadline -> failure policy):**

```go
type Resilient struct {
    primary  Limiter                 // *RedisLimiter
    fallback Limiter                 // *local.Limiter. It owns limit_divisor (constructor arg); Resilient never sees it.
    brk      *breaker.Breaker        // Redis health. Separate instance from backend breakers.
    bulkhead chan struct{}           // cap 512
    obs      Observer
}

func (r *Resilient) Allow(ctx context.Context, req Request) (Decision, error) {
    if !r.brk.Allow()                          { return r.onFailure(ctx, req, ReasonBreakerOpen) }
    select { case r.bulkhead <- struct{}{}: defer func(){ <-r.bulkhead }()
             default: r.brk.Cancel();           return r.onFailure(ctx, req, ReasonBulkheadFull) }
    start := now()
    rctx, cancel := context.WithTimeout(ctx, req.Policy.RedisTimeout)   // THE 5 ms cap (default). Also bounds go-redis pool wait.
    defer cancel()                                                      // fallback below uses the parent ctx, not rctx
    d, err := r.primary.Allow(rctx, req)       // defense in depth: client Read/Write/PoolTimeout are also 5 ms (redisstore)
    r.obs.RedisDuration(since(start), outcome(err))
    r.brk.Record(err == nil)                   // slow == timeout == failure
    if err != nil                              { return r.onFailure(ctx, req, reasonOf(err)) }
    return d, nil
}

func (r *Resilient) onFailure(ctx context.Context, q Request, why Reason) (Decision, error) {
    r.obs.Fallback(q.Policy.Name, why, q.Policy.OnStoreFailure)
    switch q.Policy.OnStoreFailure {
    case FailOpen:   return Decision{Allowed: true,  Source: SourceFailOpen},   nil
    case FailClosed: return Decision{Allowed: false, Source: SourceFailClosed}, nil
    default:         d, _ := r.fallback.Allow(ctx, q); d.Source = SourceLocal;  return d, nil
    }
}
```

Notes you must be able to defend:
- A **timed-out** Redis call may have executed; the fallback then also charges -> bounded double-charge (conservative, safe).
- The breaker exists so that when Redis is down you do **not** pay 5 ms per request. Without it, a Redis outage becomes a proxy latency incident.
- `brk.Cancel()` returns a half-open probe slot when we bail before calling Redis (bulkhead).
- **Why the explicit `context.WithTimeout`:** go-redis defaults `PoolTimeout` to `ReadTimeout + 1s`. With only `Read/WriteTimeout = 5 ms`, pool contention (all `PoolSize` connections busy) could stall a request for over a second *before* any command is sent. The ctx deadline bounds the whole call including pool wait, and `redisstore` additionally sets `PoolTimeout = 5ms` so the client itself cannot out-wait the cap. Both are tested (W2-06, W2-07).
- **`limit_divisor` lives in `local.Limiter`**, not in `Resilient`: the fallback is the only consumer, and putting it in the constructor means every call path (including any future caller of the local limiter) computes `T, tau := req.Policy.ToGCRA(l.divisor)` consistently.

**Decorator composition (in `app/wire.go`):**
`Instrumented( Traced( Resilient(redis, local) ) )`. Each wrapper implements `Limiter`.

**Local fallback table (`ratelimit/local`)** — design in ADR-6:

```go
const probeLen = 8

type slot struct {
    key uint64 // maphash of policy+subject; 0 reserved (remap 0->1)
    tat int64  // GCRA theoretical arrival time, monotonic ns. tat <= now  =>  slot is logically EMPTY
}

type shard struct {
    mu    sync.Mutex
    slots []slot   // len = power of two; pointer-free => GC never scans it
    mask  uint64
    evict uint64   // guarded by mu
    _     [16]byte // pad so sizeof(shard) == 64; asserted by test
}

type Table struct{ shards [64]shard; seed maphash.Seed }

// Take applies GCRA for hash h. All times in ns. Returns (allowed, retryAfterNs, remaining).
func (t *Table) Take(h uint64, now, T, tau, cost int64) (bool, int64, int64)
```
`Take` logic: lock shard `h & 63` -> probe up to 8 slots from `(h>>6)&mask`: match on `key==h`; remember first *reusable* slot (`tat <= now`); **keep scanning** for a key match (an expired duplicate is harmless) -> if no match: use first reusable, else evict the probe-window slot with the **smallest `tat`** (`evict++`) -> `tat' = max(slot.tat, now)`; `newTat = tat' + cost*T`; `allowAt = newTat - tau`; if `now < allowAt` reject (`retry = allowAt - now`, do not write) else write `newTat`, allow. Uses `hash/maphash` with a random per-process seed (hash-flooding resistant, stdlib).

```go
// local.Limiter implements ratelimit.Limiter on top of Table. limit_divisor is fixed at construction.
type Limiter struct {
    table   *Table
    clock   clock.Clock
    divisor int            // limit_divisor >= 1 (validated at config time)
}
func NewLimiter(t *Table, c clock.Clock, divisor int) *Limiter

func (l *Limiter) Allow(_ context.Context, r ratelimit.Request) (ratelimit.Decision, error) {
    T, tau := r.Policy.ToGCRA(l.divisor)                 // rate / divisor, applied on EVERY call
    ok, retryNs, remaining := l.table.Take(l.table.hash(r.Policy.Name, r.Key), l.clock.NowNano(), T, tau, r.Cost)
    return decisionFrom(ok, retryNs, remaining, r.Policy), nil   // never errors; Source is set by Resilient
}
```
Worked check (unit test W2-04): rate 10/s, burst 3, `divisor = 2` => `T = 200 ms`; from idle: 3 allowed, 4th rejected with `retry ≈ 200 ms` (vs 100 ms at `divisor = 1`).

### 3.3 Adaptive concurrency (`internal/adaptive`)

```go
type Outcome uint8
const (OutcomeSuccess Outcome = iota; OutcomeDropped; OutcomeIgnore)

// Sample is one control-loop window, aggregated.
type Sample struct {
    RTT         time.Duration // window p50 of TTFB (successes only)
    MaxInflight int           // peak in-flight observed in window
    Count, Drops int
}

// Algorithm is the Strategy. Called ONLY by the control loop (single writer) => impls need no locking.
type Algorithm interface {
    Update(s Sample, current int) (next int)
}

type Limiter struct {                       // one per backend
    limit    atomic.Int64                   // written only by control loop
    inflight atomic.Int64
    maxSeen  atomic.Int64                   // window peak, CAS-max
    hist     histogram                      // [64]atomic.Uint64 log-scale buckets (4 sub-buckets per power of 2)
    drops    atomic.Int64
    algo     Algorithm
    clock    clock.Clock
    // min, max, window, initial from config
}

// ---- data plane: lock-free, O(1), allocation-free ----
func (l *Limiter) TryAcquire() bool {
    for {
        cur := l.inflight.Load()
        if cur >= l.limit.Load() { return false }
        if l.inflight.CompareAndSwap(cur, cur+1) { l.noteInflight(cur + 1); return true }
    }
}
func (l *Limiter) Observe(rtt time.Duration, o Outcome) // success: hist.Add(rtt); dropped: drops.Add(1)
func (l *Limiter) Release()                              // inflight.Add(-1)  (call exactly once; see flight)
func (l *Limiter) Inflight() int64
func (l *Limiter) Limit() int64

// ---- control plane: one goroutine/backend; Tick(now) is public so tests drive it with a fake clock ----
func (l *Limiter) Run(ctx context.Context)    // ticker -> l.Tick()
func (l *Limiter) Tick()                        // snapshot+reset hist/drops/maxSeen -> Sample -> algo.Update -> limit.Store
```

**Vegas + AIMD hybrid (reference logic; constants are starting points, tuned in W4-06):**

```go
// state: minRTT (minrtt ring), backoff=0.9, minSamples=10, floorWindows=8, min/max clamps
func (v *VegasAIMD) Update(s Sample, cur int) int {
    L := float64(cur)
    switch {
    case s.Count < v.minSamples:                 // too few samples -> hold (noise guard)
        return cur
    case s.Drops > 0:                            // LOSS signal: multiplicative decrease (AIMD)
        L *= v.backoff
    case s.MaxInflight*2 < cur:                  // app-limited: limit isn't the bottleneck -> don't grow
        return cur
    default:                                     // DELAY signal: Vegas queue estimate (ADR-4 derivation)
        q := L * (1 - float64(v.minRTT.Get())/float64(s.RTT))
        lg := math.Max(1, math.Log10(L))
        alpha, beta := 3*lg, 6*lg
        switch {
        case q > 2*beta: L *= v.backoff          // severe queueing: treat like loss (fast multiplicative down)
        case q > beta:   L -= lg                 // queue building: additive decrease
        case q < alpha:  L += lg                 // little queueing: additive increase (>= +1 per window)
        }                                        // alpha <= q <= beta: hold
    }
    next := int(clamp(L, v.min, v.max))
    // Floor-reset (ADR-4): if we are pinned at the floor with no drops, the remaining latency is NOT
    // queueing we caused -> adopt the current RTT as the new baseline.
    v.minRTT.MaybeRebase(next == v.min && s.Drops == 0, s.RTT, v.floorWindows)
    return next
}
// Deliberately ASYMMETRIC (as in TCP): decreases apply immediately, increases are +lg per 250 ms window.
// No EWMA smoothing: windowed p50 + minSamples already damp noise, and smoothing made decreases too slow
// (60 -> 32 took ~8 s with 0.2 smoothing vs ~1.5 s unsmoothed; verify in the simulator, W3-02).
```

`Tick()` already converts per-request observations into one `Sample` per window (windowed p50 + drop count), so no separate "windowed" wrapper is needed for the control loop. `minrtt.go` keeps a ring of 12 × 5 s window-minimums (60 s horizon; configurable) with two rules: (1) **drift guard**: min-RTT may fall immediately but rises only as old minimums age out of the ring; (2) **`MaybeRebase`**: after `floorWindows` (default 8 = 2 s) consecutive windows with the limit pinned at `min` and zero drops, set min-RTT to the current RTT and clear the ring. Without rule (2), a genuine *service-time* increase is indistinguishable from queueing (see ADR-4) and the limit would sit at the floor until old minimums aged out of the ring. Optional active ProbeRTT is a stretch.

### 3.4 Balancer (`internal/balancer`) — pure, Strategy

```go
type Mask uint64                                     // bit i == backend i eligible; pools <= 64 backends
func (m Mask) Has(i int) bool; func (m Mask) Clear(i int) Mask; func (m Mask) Count() int

type View interface {                                // consumer-side interface; upstream.Pool implements it
    Len() int
    Load(i int) int64                                // in-flight for least-conn
}

type Balancer interface {
    Pick(v View, eligible Mask) (idx int, ok bool)   // ok=false when eligible == 0
}
// RoundRobin: atomic.Uint64 cursor, next set bit >= cursor%n.
// P2C (default "least_conn"): pick 2 random set bits, return lower Load(). Avoids herding on a stale minimum.
```

### 3.5 Circuit breaker (`internal/breaker`) — State pattern

```go
type State uint32
const (Closed State = iota; Open; HalfOpen)

type Config struct {
    MinRequests    int           // 20
    FailureRatio   float64       // 0.5
    ConsecFailures int           // 5  (fast trip)
    Window         time.Duration // 10s, split into 10 buckets
    OpenFor, MaxOpenFor time.Duration // 5s base (Redis: 1s), x2 per re-trip
    JitterPct      float64       // 0.2
    HalfOpenProbes int           // 1 concurrent probe
    CloseAfter     int           // 3 consecutive probe successes
}

type Breaker struct {
    cfg      Config
    clock    clock.Clock
    state    atomic.Uint32
    openedAt atomic.Int64
    openFor  atomic.Int64
    probes   atomic.Int32    // in-flight half-open probes
    probeOK  atomic.Int32
    consec   atomic.Int32
    win      window          // ring of buckets {epoch int64; ok, fail atomic.Uint32}
}

func (b *Breaker) State() State   // PEEK: no side effects (used by Pool.Eligible). Reports the EFFECTIVE state, see below
func (b *Breaker) Allow() bool    // may perform the Open->HalfOpen CAS and/or consume a half-open probe slot
func (b *Breaker) Record(ok bool) // MUST be called iff Allow() returned true
func (b *Breaker) Cancel()        // return probe slot without an outcome

// State pattern: stateless singletons; Breaker owns the atomics.
type state interface {
    allow(b *Breaker, now int64) bool
    record(b *Breaker, now int64, ok bool)
}
var states = [...]state{closedState{}, openState{}, halfOpenState{}}
// Transitions use CAS on b.state => exactly one goroutine wins and does the bookkeeping.
```

**Recovery path (the bug this section exists to prevent).** `Pool.Eligible()` (S4) filters on the breaker, and only `Allow()` (S6) can move `Open -> HalfOpen`. If `State()` returned the raw atomic, an Open backend would be removed from the mask forever: `Admit` would never reach `Allow()` for it and the breaker could never recover. So `State()` is a side-effect-free peek of the *effective* state, and the real transition stays in `Allow()`:

```go
// PEEK. No CAS, no probe slot, no Transition event, no writes.
func (b *Breaker) State() State {
    s := State(b.state.Load())
    if s == Open && b.clock.NowNano() >= b.openedAt.Load()+b.openFor.Load() {
        return HalfOpen                       // cooldown elapsed: eligible to be probed
    }
    return s
}

func (openState) allow(b *Breaker, now int64) bool {
    if now < b.openedAt.Load()+b.openFor.Load() { return false }        // still cooling down
    if b.state.CompareAndSwap(uint32(Open), uint32(HalfOpen)) {         // exactly one winner does the bookkeeping
        b.probes.Store(0); b.probeOK.Store(0); b.obs.Transition(Open, HalfOpen)
    }
    return halfOpenState{}.allow(b, now)     // winner AND CAS losers compete for the probe slot (max HalfOpenProbes)
}
```
Notes: (1) the two atomic loads in `State()` are not a snapshot; a re-trip racing with a peek can yield a transiently wrong answer, which is harmless because `Allow()` is authoritative and re-checks. (2) `bulwark_breaker_state` is driven by `Transition` events, not by `State()`. (3) The Redis breaker never goes through `Eligible()`; `Resilient` calls `Allow()` directly on every request, so it recovers via the same `openState.allow`. (4) Required tests: W2-01 (unit, fake clock) and W2-02 (pool level), see build plan.

### 3.6 Upstream: Backend, Pool, Admit (`internal/upstream`)

```go
type Backend struct {
    ID      string
    URL     *url.URL
    Proxy   *httputil.ReverseProxy // per-backend; Transport = pooled http.Transport; no per-request config
    Health  health.Status          // atomic
    Breaker *breaker.Breaker
    Limiter *adaptive.Limiter
    _       [..]byte               // pad
}

type Pool struct {
    Name     string
    Backends []*Backend            // immutable, len <= 64
    Balancer balancer.Balancer
}
func (p *Pool) Len() int                     { return len(p.Backends) }
func (p *Pool) Load(i int) int64             { return p.Backends[i].Limiter.Inflight() }

// S4: peek. Healthy && breaker.State() != Open && inflight < limit. No side effects.
// State() reports HalfOpen once OpenFor has elapsed, so a cooled-down backend IS eligible (otherwise the
// breaker could never recover: see §3.5). Eligible never consumes a probe slot.
func (p *Pool) Eligible() balancer.Mask

// S6: acquire. Order matters: limiter FIRST (cheap, reversible), breaker LAST (performs the Open->HalfOpen CAS,
// consumes the probe slot, and after Allow()==true we ALWAYS proceed and ALWAYS Record).
func (p *Pool) Admit(m balancer.Mask) (*Backend, bool) {
    for m != 0 {
        i, ok := p.Balancer.Pick(p, m); if !ok { return nil, false }
        b := p.Backends[i]
        if !b.Limiter.TryAcquire()   { m = m.Clear(i); continue }
        if !b.Breaker.Allow()        { b.Limiter.Release(); m = m.Clear(i); continue }
        return b, true
    }
    return nil, false
}
```

### 3.7 Proxy hot path (`internal/proxy/handler.go`) — explicit pipeline

Cross-cutting concerns (recover, request-id, trace, log) are **decorators**. The core stages S3–S7 are a **fixed, explicit pipeline** (not a generic middleware chain): they share typed state, and the *order is a correctness property* (peek -> rate limit -> acquire). Interview line: "I used decorators where order is irrelevant and an explicit pipeline where order is a correctness invariant."

```go
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
    snap  := h.cfg.Load()                              // atomic
    route := snap.Match(r)                             // S3
    if route == nil { respond.NotFound(w); return }

    mask := route.Pool.Eligible()                      // S4 (peek)
    if mask == 0 { respond.Shed(w, ReasonNoCapacity); return }

    if route.Policy != nil {                           // S5
        d, _ := h.limiter.Allow(r.Context(), ratelimit.Request{
            Policy: route.Policy, Key: route.KeyFn(r), Cost: 1})   // never errors (Resilient is total)
        respond.RateLimitHeaders(w, d)
        if !d.Allowed { respond.Limited(w, d); return }
    }

    b, ok := route.Pool.Admit(mask)                    // S6
    if !ok { respond.Shed(w, ReasonNoCapacity); return }

    h.forward(w, r, b)                                 // S7: flight := newFlight(b); defer flight.Finish(...)
}
```

`flight` (forward.go): holds `*Backend`, start time, and `released atomic.Bool`. `ModifyResponse` samples TTFB -> `Limiter.Observe` + `Breaker.Record` with classified outcome; `resp.Body` is wrapped in `trackedBody` whose `Close/EOF` calls `flight.release()` (CAS-once). `ErrorHandler` does the same for pre-header failures. A leak invariant test asserts `sum(Limiter.Inflight()) == http_inflight_requests` at quiescence.

### 3.8 Observer interfaces (DIP for telemetry)

```go
// ratelimit
type Observer interface {
    RedisDuration(d time.Duration, outcome string)
    Fallback(policy string, why Reason, mode FailureMode)
    Decision(policy string, allowed bool, src Source)
}
// adaptive
type Observer interface { LimitChanged(backend string, limit int, minRTT, sampleRTT time.Duration) }
// breaker
type Observer interface { Transition(from, to State) }
```
Implementations hold **pre-resolved** Prometheus handles (ARCH H3). Core packages ship a `NopObserver`.

---

## 4. Pattern map (what to say when asked "where are SOLID and patterns")

| Principle / Pattern | Where | Extension story (zero edits to proxy core) |
|---|---|---|
| **Strategy** | `ratelimit.Algorithm`, `adaptive.Algorithm`, `balancer.Balancer` | New algorithm/policy = new file + one `Register` line in `app/wire.go` |
| **Decorator** | `Instrumented(Traced(Resilient(..)))`; HTTP middleware | Add caching, shadow-mode, or leasing limiter by wrapping |
| **State** | `breaker` Closed/Open/HalfOpen | New state (e.g., "forced-open for maintenance") = new type |
| **Adapter / Ports** | `ScriptRunner` <- `redisstore` (go-redis), fake in tests | Swap Redis client or run tests with no Redis |
| **Dependency Inversion** | core pkgs define `Observer`/`View`/`Clock`; infra implements | Core never imports Prometheus/OTel/Redis |
| **Open/Closed** | Registry + Policy-resolved pointers | Config can name a new algorithm without code changes in `proxy`/`middleware`/`resilient` |
| **Interface Segregation** | `View` (2 methods), `Limiter` (1 method), `Clock` (1 method) | Small consumer-defined interfaces |
| **Single Responsibility** | `Resilient` = failure policy only; `Table` = storage only; `Algorithm` = math only | |

**Honest statement of "zero edits":** adding an algorithm touches **no** file in `proxy/`, `middleware/`, `ratelimit/resilient.go`, `upstream/`. It adds one new file and one registration line in the composition root (`app/wire.go`).

**v1 ships GCRA only.** The Token Bucket and Sliding Window Counter reference scripts in §5.2/§5.3 are the worked examples of this recipe and are **Post-v1** (not built, not registered, rejected by config validation).

**Recipe: add Sliding Window Log**
1. `ratelimit/slidinglog.go` implementing `Algorithm`/`Program` (+ `scripts/slidinglog.lua`, ZSET-based).
2. Register in `app/wire.go`: `reg.Register(ratelimit.SlidingLog{})`.
3. Use `algorithm: sliding_log` in YAML. Local fallback works automatically through `Policy.ToGCRA`.

**Recipe: add Weighted Round-Robin**
1. `balancer/wrr.go` implementing `Balancer`. 2. Name it in the balancer switch in `app/wire.go`.

---

## 5. Redis Lua scripts (reference logic — you implement and own these)

Common contract: **one key, one round trip, return `{allowed, remaining, retry_after_us, reset_after_us}` as integers.** The script is the **only** place time is read (`redis.call('TIME')`), so proxy clock skew is irrelevant (ADR-5).

### 5.1 GCRA

```lua
-- KEYS[1] = rl:{<policy>:<subject>}
-- ARGV[1] = T_us    emission interval, µs per event   (period_us / rate)
-- ARGV[2] = tau_us  burst tolerance                    (T_us * burst)
-- ARGV[3] = cost
local T, tau, cost = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local t   = redis.call('TIME')
local now = t[1] * 1000000 + t[2]                    -- µs; < 2^53, exact in a Lua double

local tat = tonumber(redis.call('GET', KEYS[1]))     -- nil if missing
if tat == nil or tat < now then tat = now end        -- expired/new  => bucket is full
if tat > now + tau then tat = now + tau end          -- SANITY CLAMP: a legit TAT never exceeds now+tau.
                                                     -- Protects against clock step-back / failover (ADR-5)

local new_tat  = tat + T * cost
local allow_at = new_tat - tau

if now < allow_at then                               -- REJECT (do not write)
  local remaining = math.floor((tau - (tat - now)) / T)
  if remaining < 0 then remaining = 0 end
  return {0, remaining, math.ceil(allow_at - now), math.ceil(tat - now)}
end

local ttl_ms = math.max(1, math.ceil((new_tat - now) / 1000))   -- key dies exactly when bucket would be full again
redis.call('SET', KEYS[1], string.format('%d', new_tat), 'PX', ttl_ms)   -- see gotcha (a)
local remaining = math.floor((tau - (new_tat - now)) / T)
return {1, remaining, 0, math.ceil(new_tat - now)}
```

Check by hand (interview whiteboard): rate 10/s -> `T=100000µs`, burst 3 -> `tau=300000`. From idle: req1 `new_tat=now+100000`, `allow_at=now-200000 <= now` allow; req2 `+200000`; req3 `+300000` allow (`allow_at=now`); req4 `new_tat=now+400000`, `allow_at=now+100000 > now` **reject, retry_after = 100 ms** (exactly one emission interval). Burst of exactly `burst` from idle, then one per `T`.

Guard at config time: `cost <= burst` (else it can never succeed).

### 5.2 Sliding Window Counter  *(POST-V1 reference: do not implement in v1)*

> Kept as the worked example for the §4 recipe and for the analytical comparison in `TRADEOFFS.md` ADR-1. There is no `slidingwindow.go`/`.lua` in the v1 tree.

```lua
-- KEYS[1] = rl:{<policy>:<subject>}        (a HASH: fields i=window index, c=current count, p=previous count)
-- ARGV[1] = limit   ARGV[2] = window_ms   ARGV[3] = cost
local limit, window, cost = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local t      = redis.call('TIME')
local now_ms = t[1] * 1000 + math.floor(t[2] / 1000)
local idx    = math.floor(now_ms / window)                 -- window index from REDIS clock, not client's

local h = redis.call('HMGET', KEYS[1], 'i', 'c', 'p')
local i, c, p = tonumber(h[1]), tonumber(h[2]) or 0, tonumber(h[3]) or 0
if     i == nil     then i, c, p = idx, 0, 0               -- new key
elseif idx == i + 1 then i, c, p = idx, 0, c               -- rolled exactly one window: current -> previous
elseif idx >  i + 1 then i, c, p = idx, 0, 0               -- idle >= 2 windows
end                                                        -- idx == i : same window

local elapsed = now_ms - idx * window
local est     = p * (window - elapsed) / window + c       -- weighted estimate of the sliding window
local wait    = window - elapsed                           -- ms until the window rolls

if est + cost > limit then
  local retry = wait
  if p > 0 then                                            -- estimate decays linearly as elapsed grows
    retry = math.min(wait, math.ceil((est + cost - limit) * window / p))
  end
  return {0, math.max(0, math.floor(limit - est)), math.max(1, retry) * 1000, wait * 1000}
end

c = c + cost
redis.call('HSET', KEYS[1], 'i', i, 'c', c, 'p', p)
redis.call('PEXPIRE', KEYS[1], window * 2)                 -- survives exactly long enough to be 'previous'
return {1, math.floor(limit - (est + cost)), 0, wait * 1000}
```

Properties: O(1) state (3 fields), **approximate** (assumes the previous window's events were uniformly distributed), no boundary 2x burst unlike fixed-window. `retry_after` is a conservative *hint*. Window must be ≥ 1 ms (index digits must stay within `%.14g` precision, gotcha (a)).

### 5.3 Token Bucket (logic)  *(POST-V1 reference: do not implement in v1)*

```lua
-- KEYS[1] hash {tok, ts}  ARGV: rate_per_s, burst, cost
now = TIME in µs;  tok, ts = HMGET(...);  if nil -> tok=burst, ts=now
if now < ts then now = ts end                              -- clamp clock step-back
tok = min(burst, tok + (now - ts) * rate / 1e6)           -- lazy refill: no timers, computed on access
if tok >= cost then tok = tok - cost; allowed = 1 else retry_us = ceil((cost - tok) / rate * 1e6) end
HSET key tok (string.format('%.6f', tok)) ts (string.format('%d', now))
PEXPIRE key ceil((burst - tok) / rate * 1000) + 1         -- expire when full: identical memory story to GCRA
return {allowed, floor(tok), retry_us, ceil((burst - tok) / rate * 1e6)}
```

### 5.4 Script gotchas (each is a real interview probe)

- **(a) Number formatting.** Lua->Redis argument conversion formats numbers with `%.14g`; a 16-digit µs timestamp loses precision. Always `string.format('%d', n)` before `SET`/`HSET` of large integers.
- **(b) Determinism/replication.** `TIME` is non-deterministic; safe because Redis >= 5 replicates script *effects*, not the script (we pin Redis 7.2).
- **(c) Cluster.** Exactly one key per script; hash tag `{policy:subject}` guarantees same slot. Sanitize `{`/`}` in subjects.
- **(d) Loading.** `SCRIPT LOAD` at startup and on reconnect; adapter handles `NOSCRIPT` by reloading once.
- **(e) Atomicity argument.** Redis executes a script as a single command on one thread; no other command interleaves. That kills the TOCTOU race of `GET` -> compute -> `SET` from two proxies.
- **(f) Hot key.** One key = one core. Mitigations: split a tenant into `k` sub-keys with `rate/k`, or local leasing (ADR-2).

---

## 6. Local-vs-Redis parity test (mandatory)

Property test (GCRA is the only Redis algorithm in v1): for random request sequences (cost 1, random inter-arrival under a fake clock), `local.Take` and the GCRA Lua (miniredis for speed; **real Redis in CI integration**) must produce identical allow/deny sequences. miniredis's Lua is not production Redis: the real-Redis run is the source of truth.

---

## 7. Config example (`configs/bulwark.example.yaml`)

```yaml
listen:
  https: ":8443"           # dual-stack: tcp4 + tcp6 (V6ONLY) listeners
  http:  ":8080"
  admin: "127.0.0.1:9102"
tls: { cert_file: certs/dev.crt, key_file: certs/dev.key, min_version: "1.2" }
timeouts: { read_header: 5s, read: 30s, write: 30s, idle: 120s, pre_stop: 5s, drain: 30s }

upstreams:
  - name: api
    scheme: http                 # http (HTTP/1.1) | https (HTTP/2 + HTTP/1.1 via ALPN). h2c is Post-v1
    balancer: least_conn         # least_conn (P2C) | round_robin
    backends: ["http://backend-1:9001", "http://backend-2:9002", "http://backend-3:9003"]
    transport: { dial_timeout: 1s, tls_handshake_timeout: 2s, response_header_timeout: 5s,
                 request_timeout: 10s, idle_conn_timeout: 30s, max_idle_conns_per_host: 512 }
    health:  { path: /healthz, interval: 2s, timeout: 500ms, unhealthy_threshold: 3, healthy_threshold: 2 }
    breaker: { min_requests: 20, failure_ratio: 0.5, consec_failures: 5, window: 10s,
               open_for: 5s, max_open_for: 60s, jitter_pct: 0.2, half_open_probes: 1, close_after: 3 }
    adaptive: { algorithm: vegas_aimd, initial: 20, min: 4, max: 1000, window: 250ms,
                min_samples: 10, backoff: 0.9, floor_windows: 8, min_rtt_horizon: 60s }

routes:
  - { match: { path_prefix: /api/ }, upstream: api, rate_limit: per_ip }

rate_limit:
  # redis.timeout (5ms) is applied as the ctx deadline in Resilient AND as go-redis Read/Write/PoolTimeout; client retries are disabled.
  redis:    { addr: "redis:6379", timeout: 5ms, pool_size: 64, bulkhead: 512,
              breaker: { consec_failures: 5, failure_ratio: 0.5, min_requests: 20, window: 2s,
                         open_for: 1s, max_open_for: 30s, jitter_pct: 0.2 } }
  fallback: { shards: 64, slots_per_shard: 16384, limit_divisor: 2 }   # divisor ~= expected live proxy count; passed to local.NewLimiter
  policies:
    - { name: per_ip, algorithm: gcra, rate: 100, period: 1s, burst: 200,
        key: { by: ip, ipv4_prefix: 32, ipv6_prefix: 64 }, on_store_failure: local_fallback }
    - { name: sms_send, algorithm: gcra, rate: 5, period: 60s, burst: 5,     # "5 per minute": burst of 5, then 1 per 12 s
        key: { by: header, name: X-Api-Key }, on_store_failure: fail_closed }

telemetry: { otlp_endpoint: "jaeger:4317", sample_ratio: 0.05, log_level: info, access_log_sample: 0.01 }
```

**IPv6 keying:** a single host owns a /64; limiting individual IPv6 addresses is trivially bypassed. Default key is the **/64 prefix** for IPv6 and the full address for IPv4.
