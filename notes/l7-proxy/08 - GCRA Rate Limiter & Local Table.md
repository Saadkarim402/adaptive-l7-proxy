# 08 - GCRA Rate Limiter & Local Table (`internal/ratelimit`, `local`)

Back to [[README]] · Related: [[01 - System Overview]] · [[07 - Circuit Breaker]]

## How GCRA Works (1 Integer of State = `TAT`)

```mermaid
flowchart TD
    Req["Request (now, T, tau, cost)"] --> Clamp["tat = max(slot.tat, now)<br/>newTat = tat + cost * T<br/>allowAt = newTat - tau"]
    Clamp --> Check{"now < allowAt?"}
    Check -->|Yes| Rej["429 REJECT<br/>RetryAfter = allowAt - now<br/>(do NOT write slot)"]
    Check -->|No| Allow["200 ALLOW<br/>slot.tat = newTat"]
```

## Pointer-Free Sharded Local Table (`ratelimit/local`)

```mermaid
flowchart LR
    H["64-bit maphash(policy:key)"] -->|"h & 63"| Shard["1 of 64 Shards<br/>(64B padded, own Mutex)"]
    Shard -->|"(h >> 6) & mask"| Probe["8-slot linear probe window<br/>slot = {key uint64, tat int64} (16B)"]
    Probe -->|Match| GCRA["Apply GCRA"]
    Probe -->|"No match + expired (tat <= now)"| Reuse["Reuse expired slot"]
    Probe -->|"All 8 live"| Evict["Evict min-TAT slot<br/>(harmless idle victim!)"]
```

## Why This Design?
- **Zero GC scan:** `[]slot` contains only `uint64` and `int64` (no pointers), so Go's garbage collector skips the entire 16 MiB table.
- **`limit_divisor`:** `local.Limiter` computes `ToGCRA(divisor)` so when Redis dies, 2 proxies each enforce `rate / 2`.
- **IPv6 `/64` keying:** Prevents trivial bypasses where one host rotates addresses inside its `/64` block.

---

## My Takeaways / Questions
- 
