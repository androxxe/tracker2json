# tracker2json

**Tracker TCP in, JSON webhook out.**

A single-binary gateway that speaks the GT06 GPS tracker protocol (Concox/Jimi
family), decodes position and event frames, and forwards them as JSON to your
backend. No database. No UI. No multi-tenancy.

> **Status:** pre-alpha. Nothing is implemented yet — see
> [docs/scope-v0.1.md](docs/scope-v0.1.md).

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

## Planned quick start

```bash
docker run --rm -p 5023:5023 \
  -e GPS_INGEST_SECRET=change-me \
  -e GPS_WEBHOOK_URL=https://backend.example/api/gps/v1/positions \
  ghcr.io/androxxe/tracker2json:latest
```

Not available yet. Distribution plan: [docs/distribution.md](docs/distribution.md).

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
