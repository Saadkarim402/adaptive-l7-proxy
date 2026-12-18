# 11 - Telemetry (Prometheus & Jaeger)

> **Package:** `internal/telemetry` (`metrics.go`, `tracing.go`)
> **v1 Scope:** Prometheus (`/metrics` on `:9102`) + Jaeger OTLP gRPC (`:4317`). No Grafana.

## Dependency Inversion (`Observer` Pattern)
Core packages (`ratelimit`, `breaker`, `adaptive`) **never** import Prometheus or OpenTelemetry. Instead, they define small `Observer` interfaces, and `internal/telemetry` implements them:

```mermaid
flowchart LR
    RL["ratelimit.Resilient"] -->|Observer| M["telemetry.Metrics"]
    BR["breaker.Breaker"] -->|Observer| M
    M -->|promhttp| ADMIN["Admin Server :9102 /metrics"]
    PROXY["proxy / middleware"] -->|OTel W3C TraceContext| TP["sdktrace.TracerProvider"]
    TP -->|OTLP gRPC :4317| JAEGER["Jaeger"]
```

## Key `proxy_*` Metrics
- **RED & Overhead:** `proxy_http_requests_total`, `proxy_http_request_duration_seconds`, `proxy_upstream_duration_seconds`, `proxy_overhead_seconds`, `proxy_http_inflight_requests`
- **Rate Limiting:** `proxy_ratelimit_decisions_total`, `proxy_ratelimit_redis_duration_seconds`, `proxy_ratelimit_fallback_total`, `proxy_ratelimit_redis_breaker_state`
- **Adaptive & Breakers:** `proxy_adaptive_limit`, `proxy_adaptive_inflight`, `proxy_adaptive_shed_total`, `proxy_breaker_state`, `proxy_breaker_transitions_total`, `proxy_upstream_healthy`
