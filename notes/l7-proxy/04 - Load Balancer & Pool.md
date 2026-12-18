# 04 - Load Balancer & Upstream Pool (`internal/balancer`, `internal/upstream`)

Back to [[README]] · Related: [[01 - System Overview]] · [[03 - Proxy Core (internal-proxy)]]

## How `Pool.Eligible()` (S4) & `Pool.Admit()` (S6) Work Together

```mermaid
flowchart TD
    S4["S4: Pool.Eligible()<br/>Pure peek, 0 side effects"] --> Check{"For each backend i:<br/>Healthy && Breaker.State()!=Open && Inflight < MaxLimit?"}
    Check -->|Yes| Set["mask = mask.Set(i)"]
    Check -->|No| Skip["skip bit i"]
    Set --> Empty{"mask == 0?"}
    Empty -->|Yes| Shed503["503 no_capacity<br/>(skip Redis!)"]
    Empty -->|No| S6["S6: Pool.Admit(mask)"]

    S6 --> Pick["Balancer.Pick(pool, mask)<br/>(P2C or RoundRobin)"]
    Pick --> Acq["1. b.TryAcquire() CAS<br/>2. b.Breaker.Allow()"]
    Acq -->|Both OK| Fwd["Return *Backend -> S7 Forward"]
    Acq -->|Breaker refused| Rollback["b.Release() rollback<br/>mask = mask.Clear(i)"]
    Rollback --> Pick
```

## P2C vs. Round-Robin

```mermaid
flowchart LR
    subgraph P2C["P2C (Default: least_conn)"]
        direction TB
        R1["Pick 2 distinct random bits<br/>using math/rand/v2 + nthSetBit"] --> R2["Compare Pool.Load(a) vs Pool.Load(b)"]
        R2 --> R3["Pick the lower-load backend<br/>(2 ns/op, 0 allocs)"]
    end

    subgraph RR["RoundRobin"]
        direction TB
        C1["cursor.Add(1) - 1<br/>(64-byte cache-line padded)"] --> C2["k = cursor % count<br/>(only counts eligible bits!)"]
        C2 --> C3["Return nthSetBit(mask, k)<br/>(20 ns/op, 0 allocs)"]
    end
```

---

## Key Engineering Details
1. **Why `Mask` is `uint64`:** Up to 64 backends fit in a single CPU register. Checking `mask == 0` or counting bits (`bits.OnesCount64`) is 1–2 CPU instructions with **0 heap allocations**.
2. **Why RoundRobin uses `cursor % count` (not `cursor % n`):** If backend #1 is unhealthy in `{0, 1, 2, 3}`, doing `cursor % 4` would skip `1` and send **double** traffic to backend #2 (`[25%, 0%, 50%, 25%]`). Modulo `count` (eligible bits) keeps distribution exact (`[33%, 0%, 33%, 33%]`).
3. **Why `RoundRobin` is padded to 64 bytes:** Prevents **false sharing** when 24 CPU cores atomically increment `cursor` concurrently.
4. **Why `P2C` uses `math/rand/v2`:** Top-level `rand.IntN` uses per-thread ChaCha8 state — completely lock-free and 0 allocs/op.

---

## My Takeaways / Questions
- 
