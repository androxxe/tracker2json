# AGENTS.md — tracker2json

Tracker to JSON gateway in Go. Receives GPS tracker TCP frames (GT06/Concox
first, H02 & JT808 planned), decodes them, forwards JSON to a backend webhook
via HMAC. Small command API for interval/sleep, IMEI allowlist, Prometheus
metrics. No database, no UI. Apache-2.0. Consumed by hansip for motorcycle
tracking.

## Skills

Project skills live in `.agents/skills/` (pinned in `skills-lock.json`).
Built-in skills are loaded by ID when needed.

| Skill | Source | Load when |
|---|---|---|
| `caveman` | project | **Every session, always.** Terse caveman style per global rule |
| `golang-concurrency` | project | Any TCP/connection/session-registry work |
| `golang-security` | project | Parsing frames, HMAC, any untrusted input |
| `documentation-and-adrs` | project | README, ADR, changelog, spec changes |
| `tdd-workflow` | built-in (by ID) | Decoder work — red/green with real HEX captures, no exceptions |
| `verification-loop` | built-in (by ID) | Before claiming done: `go vet`, `go test`, `go build` |

Do NOT install frontend, mobile, Laravel, or database skills in this repo.
It has none of those.

## Engineering baselines

- Single static binary, `go vet` + `go test` green before any claim of done.
- No debug artifacts in committed code. No commented-out blocks.
- Never log raw tracker payloads containing PII at info level or above.
- Keep scope: GT06 in, JSON webhook out. No database, no UI, no multi-tenancy.
- Contract with backend is specified in hansip repo:
  `specs/hansip/api/gps-gateway-contract.md` — this repo implements it,
  never redefines it silently. Contract change = ADR in both repos.
