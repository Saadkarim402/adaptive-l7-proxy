# 02 - Week 1 Notes

Back to [[README]] · Related: [[01 - System Overview]]

## Week 1 Architecture (What We Built So Far)

```mermaid
flowchart LR
    Certs["scripts/gencerts<br/>(dev.crt + dev.key)"] --> Server
    YAML["configs/proxy.example.yaml"] --> Config["internal/config<br/>Parse -> Validate -> Snapshot"]
    Config --> Proxy

    subgraph ProxyCore["cmd/proxy"]
        Server["internal/server (W1-04)<br/>tcp4 + tcp6 V6ONLY<br/>TLS 1.2/1.3 + Admin :9102"]
        Proxy["internal/proxy (W1-05)<br/>ReverseProxy + Flight CAS"]
        Clock["internal/clock<br/>Real / Fake monotonic ns"]
        Server --> Proxy
    end

    Proxy --> Mock["cmd/mockbackend (W1-03)<br/>/work (FIFO Semaphore)<br/>/healthz (bypasses queue)"]
```

---

## W1-01: Scaffold, Certs & Guardrails
- **`depguard` (`.golangci.yml`):** Core packages (`ratelimit`, `adaptive`, `breaker`, `balancer`) can only import stdlib + `internal/clock`.
- **`make certs` (`scripts/gencerts`):** Generates self-signed ECDSA P-256 cert/key (`certs/dev.crt`, `certs/dev.key`) with SANs for `localhost`, `127.0.0.1`, `::1`. Never commit private keys.
- **`internal/clock`:** Monotonic `NowNano()` with `Real` and `Fake` clocks so unit tests never use `time.Sleep`.

## W1-02: Config, Validation & Snapshot
- **Strict decode:** `yaml.NewDecoder` with `KnownFields(true)` catches typos at startup.
- **Key validations:**
  - `len(backends) <= 64` (fits in `uint64` bitmask)
  - `idle_conn_timeout < 60s` (must be less than backend keep-alive to avoid simultaneous-close `502`s)
  - `T * burst < 2^62` ns (prevents `int64` overflow in GCRA)
- **Snapshot:** `Compile()` resolves string names (`"api"`, `"per_ip"`) into direct memory pointers and sorts routes longest-prefix-first.

## W1-03: `cmd/mockbackend` (Finite-Capacity M/G/c Server)
- **Why not `time.Sleep`?** `time.Sleep` has infinite concurrency and can't reproduce queueing.
- **`Semaphore`:** Fixed `workers` pool + FIFO `waiters` queue + `ctx.Done()` cleanup.
- **`/healthz`:** Bypasses the semaphore so health checks stay fast under overload.
- **`/admin/config`:** Uses `atomic.Pointer[Config]` + `sem.SetLimit()` for live chaos changes.

## W1-04: `internal/server` (Dual-Stack TLS + Admin)
- **Dual-stack:** Separate `tcp4` (`0.0.0.0`) + `tcp6` (`[::]` with `IPV6_V6ONLY=1`).
- **TLS:** Min TLS 1.2, AEAD-only cipher suites, ALPN `["h2", "http/1.1"]`, atomic hot-reload via `GetCertificate`.
- **Admin (`:9102`):** `/healthz`, `/readyz` (flips to `503` on drain), `/metrics`.

## W1-05: `internal/proxy` v0 `[In Progress - BUILD MYSELF]`

```mermaid
stateDiagram-v2
    [*] --> InFlight: "NewFlight(onRelease)"
    InFlight --> Released: "TrackedBody.Read(EOF)"
    InFlight --> Released: "TrackedBody.Close()"
    InFlight --> Released: "ErrorHandler (502/504/499)"
    Released --> [*]: "CAS(false->true) runs onRelease() ONCE"
```

- **`NewTransport`:** `DisableCompression: true`, `MaxConnsPerHost: 0` (no hidden queue), `ForceAttemptHTTP2: true` for `https`.
- **`Flight` + `TrackedBody`:** `atomic.Bool.CompareAndSwap(false, true)` guarantees release runs **exactly once** across `EOF`, `Close()`, and `ErrorHandler`.
- **`MapError`:** `context.Canceled` → `499`, timeout/`DeadlineExceeded` → `504`, other upstream errors → `502`.

---

## My Takeaways / Questions
- 
