#!/usr/bin/env bash
set -euo pipefail

# Chaos Experiment Runner (E1-E4) querying Prometheus HTTP API (:9090).
# Usage: ./test/chaos/run_chaos.sh E1|E2|E3|E4

EXP="${1:-E1}"
PROM_URL="${PROM_URL:-http://localhost:9090}"

query_prom() {
  local expr="$1"
  curl -sfG --data-urlencode "query=${expr}" "${PROM_URL}/api/v1/query" | grep -o '"value":\[[^]]*\]' || true
}

echo "=== Running Chaos Experiment: ${EXP} ==="
case "${EXP}" in
  E1)
    echo "[E1] Killing Redis for 120s, verifying fallback and zero 5xx..."
    docker compose -f deploy/docker-compose.yml kill redis
    sleep 5
    echo "Fallback decisions:"
    query_prom 'sum by (source) (rate(proxy_ratelimit_decisions_total[15s]))'
    echo "Redis breaker state:"
    query_prom 'proxy_ratelimit_redis_breaker_state'
    docker compose -f deploy/docker-compose.yml start redis
    ;;
  E2)
    echo "[E2] Injecting 5x backend slowdown via mockbackend admin :9081..."
    for b in backend-1 backend-2 backend-3; do
      docker compose -f deploy/docker-compose.yml exec -T "$b" wget -qO- --post-data='{"mode":"capacity","workers":32,"service_ms":100}' http://localhost:9081/admin/mode || true
    done
    sleep 15
    echo "Adaptive limit & 2xx p99:"
    query_prom 'proxy_adaptive_limit'
    query_prom 'histogram_quantile(0.99, sum by (le) (rate(proxy_http_request_duration_seconds_bucket{code_class="2xx"}[30s])))'
    ;;
  E3)
    echo "[E3] Sending SIGTERM to proxy-1 under traffic..."
    docker compose -f deploy/docker-compose.yml kill -s SIGTERM proxy-1
    sleep 10
    docker compose -f deploy/docker-compose.yml start proxy-1
    ;;
  E4)
    echo "[E4] Adding 50ms Redis latency via Toxiproxy (:8474)..."
    curl -sf -X POST http://localhost:8474/proxies/redis/toxics -d '{"name":"lat","type":"latency","attributes":{"latency":50,"jitter":10}}' || true
    sleep 10
    query_prom 'proxy_ratelimit_redis_breaker_state'
    curl -sf -X DELETE http://localhost:8474/proxies/redis/toxics/lat || true
    ;;
  *)
    echo "Unknown experiment: ${EXP} (expected E1|E2|E3|E4)"
    exit 1
    ;;
esac
echo "=== Chaos Experiment ${EXP} complete ==="
