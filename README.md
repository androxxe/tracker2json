# tracker2json

**Tracker TCP in, JSON webhook out.**

A single-binary gateway that speaks the GT06 GPS tracker protocol (Concox/Jimi
family), decodes position and event frames, and forwards them as JSON to your
backend. No database. No UI. No multi-tenancy.

> **Status:** alpha. M1–M5 are implemented in code (decoder, TCP/ACK,
> forwarding, config pull/cache/reload, command API, metrics, packaging) and
> the M6 simulator is included. Gates that need hardware or soak time have not
> been run: M1 (≥5 captures from a physical device) and M4 (24-hour soak). The
> M6 local 1,000-session benchmark is recorded below; production-network load
> has not been tested.

## Why this exists

Traccar is excellent if you need 200 protocols, a web UI, reports, and its own
database. If you only need one protocol and a webhook into a backend you already
have, Traccar is a lot of machinery to operate — and it becomes the source of
truth for data that belongs to your application.

`tracker2json` does one job: terminate the device TCP connection, acknowledge
frames so devices stop retransmitting, decode them, and hand JSON to your
backend over HTTP with HMAC.

## Positioning

| | Traccar | tracker2json |
|---|---|---|
| Protocols | 200+ | GT06 (H02, JT808 planned) |
| Storage | Own database | None |
| UI | Yes | None |
| Source of truth | Traccar | **Your backend** |
| Footprint | JVM, ~300MB RAM | Static binary, ~20MB image |

If you need reports, playback, and a map out of the box, use Traccar. If you
have your own backend and only need the protocol edge, use this.

## Quick start

Run the gateway plus a mock receiver that accepts a demo IMEI:

```bash
cp .env.example .env
# put a generated value into GPS_INGEST_SECRET in .env:
openssl rand -hex 32
docker compose up --build
```

In a second terminal, feed it a simulated device:

```bash
go run ./cmd/gt06sim \
  -addr 127.0.0.1:5023 \
  -imei 864717003283581 \
  -interval 5s
```

The mock receiver logs positions and events every five seconds. Port `8080`
(command API, `/health`, `/metrics`) is intentionally not published by compose;
it is internal.

Run the binary directly:

```bash
GPS_BACKEND_URL=https://backend.example \
GPS_INGEST_SECRET=replace-with-the-backend-shared-secret \
GPS_CONFIG_CACHE=./config.json \
go run ./cmd/tracker2json
```

## Configuration

| Env | Default | Notes |
|---|---|---|
| `GPS_BACKEND_URL` | required | Absolute `http(s)` URL, no trailing path |
| `GPS_INGEST_SECRET` | required | HMAC secret shared with the backend |
| `GPS_TCP_ADDR` | `:5023` | GT06 device listener |
| `GPS_TCP_IDLE_TIMEOUT` | `10m` | Idle timeout after login; pre-login sockets get 60s |
| `GPS_HTTP_TIMEOUT` | `10s` | Backend HTTP client timeout |
| `GPS_HTTP_ADDR` | `:8080` | Command API, health, metrics — bind internally |
| `GPS_MAX_CONNECTIONS` | `10000` | TCP session cap; excess connections are rejected |
| `GPS_DEVICE_CIDRS` | empty (allow all) | Optional comma-separated source CIDRs, e.g. `10.0.0.0/8` |
| `GPS_CAPTURE_HEX` | empty (off) | Append complete RX/TX frames to this `0600` file |
| `GPS_CONFIG_CACHE` | `/var/lib/tracker2json/config.json` | Atomic JSON cache |
| `GPS_DEVICE_TZ` | `UTC` | GT06 date/time carries no zone |
| `GPS_CONFIG_POLL` | `5m` | Config polling interval |
| `GPS_CONFIG_JITTER` | `30s` | Poll jitter (`±`) |
| `GPS_CONFIG_MAX_STALE` | `30m` | Older config still serves, increments a metric |
| `GPS_COMMAND_TTL` | `10m` | Pending command lifetime |
| `GPS_DEVICE_PASSWORD` | `000000` | Used by command templates |
| `GPS_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

Without a config snapshot the gateway is **fail-closed**: every IMEI is
rejected and `config_missing_total` rises.

For local compose runs, `.env` is loaded automatically and passed through to the
gateway. It is gitignored; `.env.example` is the committed template. Real
deployments should inject the same variables from the platform secret store.

### HEX capture (opt-in)

For M1 validation, capture real device traffic without `tcpdump`:

```bash
GPS_CAPTURE_HEX=./captures/device.hexcap go run ./cmd/tracker2json
```

The file is created `0600`, appends complete CRC-valid frames, and contains
device identifiers and coordinates — treat it as PII. Format:

```
# format: <timestamp> <RX|TX> <frame-hex>
2026-12-02T10:00:00Z RX 78780d01086471700328358100093f040d0a
2026-12-02T10:00:00Z TX 787805010009d9dc0d0a
```

Extract device frames only:

```bash
awk '$2=="RX" {print $3}' captures/device.hexcap
```

Default is off; nothing is written unless `GPS_CAPTURE_HEX` is set.

## Command API

```bash
BODY='{"command":"set_interval","params":{"seconds":30},"request_id":"uuid"}'
TS=$(date +%s)
HEX=$(printf %s "$BODY" | xxd -p | tr -d '\n')
SIG=$(printf '%s.%s' "$TS" "$HEX" | openssl dgst -sha256 -hmac "$GPS_INGEST_SECRET" -hex | awk '{print $NF}')

curl -s -X POST http://127.0.0.1:8080/api/v1/commands/864717003283581 \
  -H 'Content-Type: application/json' \
  -H "X-Gps-Timestamp: $TS" \
  -H "X-Gps-Signature: $SIG" \
  -d "$BODY"
```

| Command | Params | Default device text |
|---|---|---|
| `set_interval` | `seconds`: 10, 30, 300 | `D0,0,0000,00.30,0` |
| `sleep` | `{}` | `D2,0,0000,0` |
| `wake` | `{}` | `D3,0,0000,0` |
| `locate_now` | `{}` | `DWXX#` |
| `reboot` | `{}` | `RESET#` |

> **Vendor validation required.** GT06 v1.8.1 only documents `DWXX#`,
> `DYD#`/`HFYD#`, and `ADDRESS`. The `set_interval`, `sleep`, `wake`, and
> `reboot` defaults are placeholders for newer GT06N firmware. Override each
> template without a code change:
>
> ```bash
> GPS_CMD_SET_INTERVAL='D0,0,0000,{{interval}},0'
> GPS_CMD_SLEEP='...'
> GPS_CMD_WAKE='...'
> GPS_CMD_LOCATE_NOW='DWXX,{{password}}#'
> GPS_CMD_REBOOT='...'
> ```
>
> `{{interval}}` is `MM.SS`, `{{seconds}}` is raw seconds, `{{password}}` is
> `GPS_DEVICE_PASSWORD`. Validate against the pilot firmware before relying on
> these commands.

Offline devices receive the command on their next login. The response is `202`
with `delivered:false`; online devices return `200` with `delivered:true`.

> **Command API uses the same HMAC as config reload.** The backend must send
> `X-Gps-Timestamp` and `X-Gps-Signature` over the raw body. Keep `:8080` on a
> private network even with HMAC.

## Architecture

```
device --TCP:5023--> GT06 reader --> ACK
                         |
                         +--> position queue --> POST /api/gps/v1/positions
                         +--> event queue    --> POST /api/gps/v1/events
                         +--> command frames <-- POST /api/v1/commands/{imei}

backend --GET /api/gps/v1/config--> atomic config cache (fence + allowlist)
backend --POST /api/v1/config/reload--> synchronous refresh (HMAC)
```

Positions and events use separate bounded worker queues so a safety event never
waits behind routine positions (ADR 002). Queue overflow increments
`queue_dropped_total` and `forward_failed_total`; there is no implicit batching.

Routine `0x12` frames carry no ACC or voltage field on many firmwares. The
gateway carries forward the last ACC state and battery voltage reported by that
session's `0x13`, `0x16`, `0x22`, or `0x94` frame, so a position does not
fabricate `ignition:false` after the device has reported the real state. If a
device never reports ACC, `ignition` stays `false`.

Events are enqueued immediately into their own worker pool, never behind
routine positions. If that pool's buffer is full, the event is dropped and
counted; a warn log is emitted.

## Verify

```bash
gofmt -l ./cmd ./internal
go vet ./...
go test -race ./...
go build ./...
```

Decoder tests use the Concox GT06 v1.8.1 examples and public captures from
Traccar's test suite (login, location, SOS alarm, status, heartbeat). Replace
them with captures from the pilot device before claiming M1.

Local M6 benchmark (loopback, mock receiver, macOS) via
`./scripts/benchmark.sh --conns 1000 --interval 5 --duration 30`:

| Metric | Value |
|---|---|
| Requested / peak active sessions | 1,000 / 1,000 |
| Positions forwarded | 5,000 |
| Throughput | 161.3 positions/s |
| Backend request average | 0.3 ms |
| Backend request p95 (bucket) | 5.0 ms |
| Gateway RSS mid-run / final | 31.1 MB / 29.5 MB |
| `forward_failed_total` / `queue_dropped_total` | 0 / 0 |

p95 is the upper bound of the first Prometheus histogram bucket at or above
the 95th percentile, not an exact percentile. This is a loopback functional
benchmark, not a production network capacity test.

### M4 soak

Long-running soak with periodic reconnects and RSS/counter sampling:

```bash
./scripts/soak.sh \
  --conns 100 \
  --interval 30 \
  --duration 86400 \
  --sample 60 \
  --reconnect-every 600 \
  --out captures/soak.tsv
```

The script fails if the gateway process dies or `forward_failed_total` /
`queue_dropped_total` become non-zero. The 24-hour gate has **not** been run
yet; a 20-second, 10-session smoke passes with 0 failures and ~15–18MB RSS.

## Docs

| Doc | Isi |
|---|---|
| [docs/scope-v0.1.md](docs/scope-v0.1.md) | In/out scope, milestones, gates |
| [docs/contract-v1.md](docs/contract-v1.md) | Kontrak webhook + command API v1 |
| [docs/distribution.md](docs/distribution.md) | Image, release, CI |
| [docs/decisions/001-gt06-only-stateless.md](docs/decisions/001-gt06-only-stateless.md) | Kenapa satu protokol, tanpa DB |
| [docs/decisions/002-ingest-two-paths.md](docs/decisions/002-ingest-two-paths.md) | Kenapa posisi dan event dipisah |
| [docs/decisions/003-config-from-backend.md](docs/decisions/003-config-from-backend.md) | Kenapa config di-pull + cache + push invalidation |

## License

Apache-2.0.
