# 10 - Resilient Redis Rate Limiter

> **Packages:** `internal/ratelimit` (`RedisLimiter`, `Resilient`) + `internal/ratelimit/redisstore` (`go-redis/v9` adapter)

## Failure-Protected Flow (`Resilient.Allow`)
`Resilient.Allow` is a **total function** (never returns a non-nil error):

```mermaid
flowchart TD
    REQ["Allow(ctx, req)"] --> BRK{"Redis Breaker Allow()?"}
    BRK -->|No: Open| FB["onFailure(ReasonBreakerOpen)"]
    BRK -->|Yes| BH{"Bulkhead slot (< 512)?"}
    BH -->|Full| CANCEL["brk.Cancel()"] --> FB2["onFailure(ReasonBulkheadFull)"]
    BH -->|Acquired| TO["WithTimeout(5ms) + Redis Read/Write/Pool=5ms"]
    TO --> EVAL["RedisLimiter.Allow -> EVALSHA (NOSCRIPT -> SCRIPT LOAD)"]
    EVAL --> REC["brk.Record(err == nil) + obs.RedisDuration()"]
    REC -->|err == nil| OK["Return Decision (SourceRedis)"]
    REC -->|err != nil| FB3["onFailure(Timeout / Error)"]
    FB & FB2 & FB3 --> MODE{"OnStoreFailure"}
    MODE -->|FailOpen| FO["Allowed: true (SourceFailOpen)"]
    MODE -->|FailClosed| FC["Allowed: false (SourceFailClosed)"]
    MODE -->|LocalFallback| LOC["local.Limiter (64-shard Table, rate/divisor)"]
```

## Key Details
- **Why `context.WithTimeout` + `PoolTimeout = 5ms`?** `go-redis` defaults `PoolTimeout` to `ReadTimeout + 1s`, so pool contention could stall a request for over a second before a command is even sent. Both `redisstore.NewClient` and `Resilient.Allow` cap the call at `5ms`.
- **`NOSCRIPT` recovery:** `redisstore.Runner.Run` runs `EVALSHA` first; if Redis restarted/flushed scripts (`NOSCRIPT`), it calls `SCRIPT LOAD` and retries `EVALSHA` once transparently.
