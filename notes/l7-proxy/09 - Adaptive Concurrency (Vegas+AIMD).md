# 09 - Adaptive Concurrency (Vegas+AIMD)

> **Package:** `internal/adaptive` (pure stdlib + `internal/clock`, enforced by `depguard`)

## Why It Exists
- **Rate Limiter (`internal/ratelimit`)** guards *client fairness* (timestamps & quotas per IP/key).
- **Adaptive Limiter (`internal/adaptive`)** guards *backend stability* (monitors live RTT & inflight concurrency to shed excess load before backend queues explode into timeouts).

## Hot Path vs Control Plane
```mermaid
flowchart LR
    subgraph HotPath["Data Plane (Lock-Free, 0 allocs/op)"]
        A["TryAcquire()"] -->|"CAS inflight < limit"| B["Forward to Backend"]
        B --> C["Observe(rtt, Outcome)"]
        C -->|"atomic.Add(1)"| H["64-Bucket Log Histogram"]
        C --> R["Release() inflight.Add(-1)"]
    end
    subgraph Control["Control Plane (Tick every 250ms)"]
        T["Tick()"] -->|"Swap(0) buckets"| Q["p50 RTT + Count + Drops"]
        Q --> V["VegasAIMD / AIMD Update()"]
        V -->|"limit.Store(next)"| L["Atomic Limit L"]
    end
```

## Vegas+AIMD Decision Flow
```mermaid
flowchart TD
    S["Sample: p50 RTT, MaxInflight, Count, Drops"] --> M{"Count < MinSamples?"}
    M -->|Yes| H1["Hold (or backoff on Drops)"]
    M -->|No| E["q = L * (1 - minRTT / RTT)"]
    E --> D{"Drops > 0 OR q > 2β?"}
    D -->|Yes| B["Multiplicative Backoff: L *= backoff"]
    D -->|No| A{"MaxInflight * 2 < L?"}
    A -->|Yes| H2["App-Limited: Hold L steady"]
    A -->|No| HI{"q > β?"}
    HI -->|Yes| DEC["Linear Drain: L -= lg"]
    HI -->|No| LO{"q < α?"}
    LO -->|Yes| INC["Probe Up: L += lg"]
    LO -->|No| STEADY["In Band [α, β]: Hold L"]
```

## Key Design Details
- **64-Bucket Log Histogram (`histogram.go`):** 4 sub-buckets per power of 2 (`100µs` base unit up to ~`6.55s`), giving $\le 12.5\%$ worst-case quantization error for `p50` with zero heap allocations.
- **`minRTTRing` Rebase (`minrtt.go`):** Tracks the sliding minimum RTT and resets the floor if RTT stays $> 1.25\times \text{minRTT}$ for `floorWindows` consecutive ticks so a permanent baseline shift doesn't permanently throttle the proxy.
- **App-Limited Guard:** If `MaxInflight * 2 < L`, traffic is too quiet to probe higher, so `L` stays flat instead of drifting upward unboundedly.
