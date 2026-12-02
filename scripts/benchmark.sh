#!/usr/bin/env bash
set -euo pipefail

# M6 load benchmark: 1,000 GT06 sessions against the local gateway and mock
# receiver. Loopback only; numbers are functional, not production capacity.

CONNS=1000
INTERVAL=5
DURATION=30
TCP_PORT=15030
HTTP_PORT=18090
MOCK_PORT=19010
SETTLE=3

while [[ $# -gt 0 ]]; do
  case "$1" in
    --conns) CONNS="$2"; shift 2 ;;
    --interval) INTERVAL="$2"; shift 2 ;;
    --duration) DURATION="$2"; shift 2 ;;
    --tcp-port) TCP_PORT="$2"; shift 2 ;;
    --http-port) HTTP_PORT="$2"; shift 2 ;;
    --mock-port) MOCK_PORT="$2"; shift 2 ;;
    --settle) SETTLE="$2"; shift 2 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TMP=$(mktemp -d "${TMPDIR:-/tmp}/tracker2json-bench.XXXXXX")
PIDS=()

cleanup() {
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null || true
  done
  for pid in "${PIDS[@]:-}"; do
    wait "$pid" 2>/dev/null || true
  done
  rm -rf "$TMP"
}
trap cleanup EXIT

SECRET="bench-secret-$(openssl rand -hex 24)"

echo "building binaries..." >&2
(
  cd "$ROOT"
  go build -o "$TMP/gateway" ./cmd/tracker2json
  go build -o "$TMP/mockreceiver" ./cmd/mockreceiver
  go build -o "$TMP/gt06sim" ./cmd/gt06sim
)

GPS_INGEST_SECRET="$SECRET" "$TMP/mockreceiver" \
  -addr "127.0.0.1:${MOCK_PORT}" \
  -devices "$CONNS" >"$TMP/mock.log" 2>&1 &
PIDS+=("$!")

GPS_BACKEND_URL="http://127.0.0.1:${MOCK_PORT}" \
GPS_INGEST_SECRET="$SECRET" \
GPS_TCP_ADDR="127.0.0.1:${TCP_PORT}" \
GPS_HTTP_ADDR="127.0.0.1:${HTTP_PORT}" \
GPS_CONFIG_CACHE="$TMP/config.json" \
GPS_LOG_LEVEL=warn \
"$TMP/gateway" >"$TMP/gateway.log" 2>&1 &
GATEWAY_PID=$!
PIDS+=("$GATEWAY_PID")

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${HTTP_PORT}/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
if ! curl -fsS "http://127.0.0.1:${HTTP_PORT}/health" >/dev/null 2>&1; then
  echo "gateway did not become healthy" >&2
  cat "$TMP/gateway.log" >&2
  exit 1
fi

# Give the first config fetch time to complete before devices log in.
sleep 1

START=$(date +%s)
"$TMP/gt06sim" \
  -addr "127.0.0.1:${TCP_PORT}" \
  -imei 864717003283581 \
  -conns "$CONNS" \
  -interval "${INTERVAL}s" \
  -duration "${DURATION}s" >"$TMP/sim.log" 2>&1 &
SIM_PID=$!
PIDS+=("$SIM_PID")

MID_SLEEP=$((DURATION / 2))
if [[ "$MID_SLEEP" -gt 0 ]]; then
  sleep "$MID_SLEEP"
fi
MID=$(curl -fsS "http://127.0.0.1:${HTTP_PORT}/metrics")
MID_RSS_KB=$(ps -o rss= -p "$GATEWAY_PID" | awk '{print $1}')

wait "$SIM_PID"
END=$(date +%s)
sleep "$SETTLE"
FINAL=$(curl -fsS "http://127.0.0.1:${HTTP_PORT}/metrics")
FINAL_RSS_KB=$(ps -o rss= -p "$GATEWAY_PID" | awk '{print $1}')

positions=$(printf '%s\n' "$FINAL" | awk '$1=="positions_total" {print $2+0; exit}')
failed=$(printf '%s\n' "$FINAL" | awk 'index($1,"forward_failed_total")==1 {s+=$2} END {print s+0}')
dropped=$(printf '%s\n' "$FINAL" | awk 'index($1,"queue_dropped_total")==1 {s+=$2} END {print s+0}')
duplicate=$(printf '%s\n' "$FINAL" | awk 'index($1,"duplicate_imei_total")==1 {s+=$2} END {print s+0}')
mid_conns=$(printf '%s\n' "$MID" | awk '$1=="connections_active" {print $2+0; exit}')
lat_count=$(printf '%s\n' "$FINAL" | awk 'index($1,"backend_request_duration_seconds_count")==1 && index($1,"path=\"/api/gps/v1/positions\"")>0 {print $2+0; exit}')
lat_sum=$(printf '%s\n' "$FINAL" | awk 'index($1,"backend_request_duration_seconds_sum")==1 && index($1,"path=\"/api/gps/v1/positions\"")>0 {print $2+0; exit}')

target=$(awk -v c="$lat_count" 'BEGIN {print c * 0.95}')
p95=$(printf '%s\n' "$FINAL" | awk -v target="$target" -v count="$lat_count" '
  count == 0 { exit }
  index($1, "backend_request_duration_seconds_bucket") == 1 &&
  index($1, "path=\"/api/gps/v1/positions\"") > 0 {
    if (match($1, /le="[^"]*"/) == 0) next
    le = substr($1, RSTART + 4, RLENGTH - 5)
    if (le == "+Inf") next
    if (($2 + 0) >= target) { print le; exit }
  }
')
elapsed=$((END - START))
throughput=$(awk -v n="$positions" -v s="$elapsed" 'BEGIN {if (s > 0) printf "%.1f", n / s; else print "0"}')
avg_ms=$(awk -v sum="$lat_sum" -v count="$lat_count" 'BEGIN {if (count > 0) printf "%.1f", (sum / count) * 1000; else print "n/a"}')
p95_ms=$(awk -v p="$p95" 'BEGIN {if (p != "") printf "%.1f", p * 1000; else print "n/a"}')
mid_rss_mb=$(awk -v kb="$MID_RSS_KB" 'BEGIN {printf "%.1f", kb / 1024}')
final_rss_mb=$(awk -v kb="$FINAL_RSS_KB" 'BEGIN {printf "%.1f", kb / 1024}')

cat <<EOF
# tracker2json M6 benchmark (loopback)

| Metric | Value |
|---|---|
| Requested sessions | ${CONNS} |
| Peak active sessions (mid-run) | ${mid_conns} |
| Position interval | ${INTERVAL}s |
| Run duration | ${DURATION}s (+${SETTLE}s settle) |
| Positions forwarded | ${positions} |
| Throughput | ${throughput} positions/s |
| Backend request average | ${avg_ms} ms |
| Backend request p95 (bucket) | ${p95_ms} ms |
| Gateway RSS mid-run | ${mid_rss_mb} MB |
| Gateway RSS final | ${final_rss_mb} MB |
| forward_failed_total | ${failed} |
| queue_dropped_total | ${dropped} |
| duplicate_imei_total | ${duplicate} |

Simulator summary: $(tail -n 1 "$TMP/sim.log")
EOF
