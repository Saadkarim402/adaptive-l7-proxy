# Useful PromQL Queries (`proxy_*`)

```promql
# p99 of successful requests (exclude 429/503 shed)
histogram_quantile(0.99, sum by (le) (rate(proxy_http_request_duration_seconds_bucket{code_class="2xx"}[30s])))

# Goodput (2xx RPS)
sum(rate(proxy_http_requests_total{code_class="2xx"}[15s]))

# Adaptive shed ratio
sum(rate(proxy_adaptive_shed_total[15s])) / sum(rate(proxy_http_requests_total[15s]))

# Rate-limiter decision source mix (redis vs local vs fail_open/closed)
sum by (source) (rate(proxy_ratelimit_decisions_total[15s]))

# Redis breaker state (0=closed, 1=open, 2=half_open)
proxy_ratelimit_redis_breaker_state
```
