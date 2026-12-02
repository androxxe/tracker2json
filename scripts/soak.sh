#!/usr/bin/env bash
set -euo pipefail

# M4 soak: long-running sessions with periodic reconnects while sampling
# gateway RSS and counters. Loopback only.

CONNS=100
INTERVAL=30
DURATION=86400
SAMPLE=60
RECONNECT=600
TCP_PORT=15031
HTTP_PORT=18091
MOCK_PORT=19011
OUT=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --conns) CONNS="$2"; shift 2 ;;
    --interval) INTERVAL="$2"; shift 2 ;;
    --duration) DURATION="$2"; shift 2 ;;
    --sample) SAMPLE="$2"; shift 2 ;;
    --reconnect-every) RECONNECT="$2"; shift 2 ;;
    --tcp-port) TCP_PORT="$2"; shift 2 ;;
    --http-port) HTTP_PORT="$2"; shift 2 ;;
    --mock-port) MOCK_PORT="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TMP=$(mktemp -d "${TMPDIR:-/tmp}/tracker2json-soak.XXXXXX")
SAMPLES="$TMP/samples.tsv"
if [[ -n "$OUT" ]]; then
  mkdir -p "$(dirname "$OUT")"
  SAMPLES="$OUT"
fi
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

SECRET="soak-secret-$(openssl rand -hex 24)"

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
sleep 1

printf 'timestamp\tgateway\trss_kb\tconnections\tpositions\tfailed\tdropped\n' >"$SAMPLES"
START=$(date +%s)

"$TMP/gt06sim" \
  -addr "127.0.0.1:${TCP_PORT}" \
  -imei 864717003283581 \
  -conns "$CONNS" \
  -interval "${INTERVAL}s" \
  -duration "${DURATION}s" \
  -reconnect-every "${RECONNECT}s" >"$TMP/sim.log" 2>&1 &
SIM_PID=$!
PIDS+=("$SIM_PID")

gateway_ok=1
while kill -0 "$SIM_PID" 2>/dev/null; do
  if ! METRICS=$(curl -fsS "http://127.0.0.1:${HTTP_PORT}/metrics"); then
    gateway_ok=0
    break
  fi
  RSS_KB=$(ps -o rss= -p "$GATEWAY_PID" 2>/dev/null | awk '{print $1}')
  CONNECTIONS=$(printf '%s\n' "$METRICS" | awk '$1=="connections_active" {print $2+0; exit}')
  POSITIONS=$(printf '%s\n' "$METRICS" | awk '$1=="positions_total" {print $2+0; exit}')
  FAILED=$(printf '%s\n' "$METRICS" | awk 'index($1,"forward_failed_total")==1 {s+=$2} END {print s+0}')
  DROPPED=$(printf '%s\n' "$METRICS" | awk 'index($1,"queue_dropped_total")==1 {s+=$2} END {print s+0}')
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$GATEWAY_PID" "${RSS_KB:-0}" "${CONNECTIONS:-0}" \
    "${POSITIONS:-0}" "${FAILED:-0}" "${DROPPED:-0}" >>"$SAMPLES"
  REMAIN=$((DURATION - ($(date +%s) - START)))
  if [[ "$REMAIN" -le 0 ]]; then
    break
  fi
  if [[ "$SAMPLE" -lt "$REMAIN" ]]; then
    sleep "$SAMPLE"
  else
    sleep "$REMAIN"
  fi
done

if [[ "$gateway_ok" -ne 1 ]]; then
  kill "$SIM_PID" 2>/dev/null || true
fi
wait "$SIM_PID" || true
END=$(date +%s)

if [[ "$gateway_ok" -eq 1 ]]; then
  FINAL=$(curl -fsS "http://127.0.0.1:${HTTP_PORT}/metrics")
  FINAL_RSS=$(ps -o rss= -p "$GATEWAY_PID" 2>/dev/null | awk '{print $1}')
  FINAL_CONNECTIONS=$(printf '%s\n' "$FINAL" | awk '$1=="connections_active" {print $2+0; exit}')
  POSITIONS=$(printf '%s\n' "$FINAL" | awk '$1=="positions_total" {print $2+0; exit}')
  FAILED=$(printf '%s\n' "$FINAL" | awk 'index($1,"forward_failed_total")==1 {s+=$2} END {print s+0}')
  DROPPED=$(printf '%s\n' "$FINAL" | awk 'index($1,"queue_dropped_total")==1 {s+=$2} END {print s+0}')
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$GATEWAY_PID" "${FINAL_RSS:-0}" "${FINAL_CONNECTIONS:-0}" \
    "${POSITIONS:-0}" "${FAILED:-0}" "${DROPPED:-0}" >>"$SAMPLES"
else
  POSITIONS=0
  FAILED=0
  DROPPED=0
fi

read -r SAMPLES_N RSS_MIN RSS_MAX <<<"$(awk -F'\t' 'NR>1 {n++; if (min=="" || $3<min) min=$3; if ($3>max) max=$3} END {print n+0, min+0, max+0}' "$SAMPLES")"
ELAPSED=$((END - START))
RSS_MIN_MB=$(awk -v kb="$RSS_MIN" 'BEGIN {printf "%.1f", kb/1024}')
RSS_MAX_MB=$(awk -v kb="$RSS_MAX" 'BEGIN {printf "%.1f", kb/1024}')

result="PASS"
if [[ "$gateway_ok" -ne 1 || "$FAILED" -ne 0 || "$DROPPED" -ne 0 ]]; then
  result="FAIL"
fi

cat <<EOF
# tracker2json M4 soak (loopback)

| Metric | Value |
|---|---|
| Sessions | ${CONNS} |
| Position interval | ${INTERVAL}s |
| Forced reconnect | ${RECONNECT}s |
| Target duration | ${DURATION}s |
| Actual duration | ${ELAPSED}s |
| Samples | ${SAMPLES_N} |
| Positions forwarded | ${POSITIONS} |
| RSS min / max | ${RSS_MIN_MB} MB / ${RSS_MAX_MB} MB |
| forward_failed_total | ${FAILED} |
| queue_dropped_total | ${DROPPED} |
| Result | ${result} |

Samples: ${SAMPLES}
Simulator summary: $(tail -n 1 "$TMP/sim.log" 2>/dev/null || echo n/a)
EOF

if [[ "$result" != "PASS" ]]; then
  exit 1
fi
