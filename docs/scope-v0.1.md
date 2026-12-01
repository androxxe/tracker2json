# Scope v0.1

> **Status:** pre-alpha, belum ada kode
> **Tanggal:** 2026-12-01

## Tujuan

Gateway kecil yang menutup satu jalur: **perangkat GT06 → JSON webhook**.

Bukan platform. Bukan pengganti Traccar secara umum. Pengganti Traccar **untuk
kasus satu protokol + backend sendiri**.

## In scope v0.1

| Area | Isi |
|---|---|
| Transport | TCP listener `:5023` |
| Protokol | GT06/Concox: login `0x01`, location `0x12`/`0x22`, status `0x13`, alarm `0x16`, heartbeat varian `0x94` |
| Framing | `7878` (short) / `7979` (long), length, serial 2B, CRC-ITU 2B, stop `0D0A` |
| ACK | Wajib per frame. Tanpa ACK device retransmit terus |
| Session | `map[imei]*conn`, cleanup koneksi mati, deteksi IMEI duplikat |
| Forward | `POST` JSON per posisi ke `/api/gps/v1/positions` + HMAC |
| Event | `POST` JSON ke `/api/gps/v1/events` (fence, SOS fisik, tamper, low battery) |
| Config | `GET /api/gps/v1/config` (polling 5 menit + ETag), cache JSON lokal, fail-closed |
| Config reload | `POST /api/v1/config/reload` — push invalidation dari backend |
| Command API | `POST /api/v1/commands/{imei}`: `set_interval`, `sleep`, `wake`, `locate_now`, `reboot` |
| Allowlist | IMEI tak dikenal ditolak di gerbang, dihitung di metrik |
| Observability | `/health`, `/metrics` (Prometheus) |
| Packaging | Static binary multi-arch, image distroless non-root |

## Out of scope — permanen, bukan "nanti"

| Hal | Alasan |
|---|---|
| Database | Backend pemilik data. Gateway stateless |
| Web UI / dashboard | Bukan produk ini |
| Multi-tenant / user management | Di backend |
| **CRUD fence / allowlist** | Milik backend. Gateway hanya `GET` snapshot read-only |
| **UI warga menggeser zona** | v0.1: fence = batas cluster. Kolom override ada di schema, tidak dipakai |
| Geofence **keputusan** | Policy di backend. Gateway hanya boleh menandai fakta geometri |
| Consent / privacy logic | Policy di backend |
| Reporting, trip history | Di backend |
| Protokol lain (H02, JT808) | Direncanakan, tapi bukan v0.1 |
| LBS → koordinat | Butuh API pihak ketiga, ditunda |

## Milestones

| # | Milestone | Keluar | Gate |
|---|---|---|---|
| M1 | Framing + decoder + unit test | Hex sample → struct | Test dengan ≥5 capture HEX asli dari perangkat, termasuk login/location/alarm |
| M2 | TCP listener + ACK + forward | Device (atau simulator) kirim, backend terima | Device tidak retransmit; posisi sampai ke webhook |
| M2b | Config pull + cache + reload | Gateway tahu allowlist & fence | Perubahan fence berlaku ≤5 menit; push reload <1 detik; start tanpa backend = fail-closed |
| M3 | Command API | Backend bisa ubah interval / suruh sleep | Perintah sampai ke device lewat GPRS, bukan SMS |
| M4 | Reliability | Reconnect, dedupe, backpressure, metrik | Soak 24 jam tanpa restart/leak; `go test -race` bersih |
| M5 | Packaging | Image + release + compose contoh | `docker run` jalan di amd64 & arm64 |
| M6 | Simulator 1.000 koneksi | Load test | Ukur req/detik, latency p95, RAM; hasil dicatat |

Urutan tidak boleh dibalik: M1 sebelum M2, karena decoder yang salah akan
terlihat "jalan" di M2 tapi mengirim posisi ngawur.

## Gate kualitas

Semua wajib hijau sebelum klaim selesai:

```
go vet ./...
go test -race ./...
go build ./...
```

Tidak ada pengecualian untuk "nanti dibenerin".

## Kontrak

Implementasi mengikuti [contract-v1.md](contract-v1.md). Kontrak tidak boleh
diubah di repo ini tanpa ADR di kedua sisi (repo ini + backend).

## Risiko yang diterima

| Risiko | Mitigasi |
|---|---|
| Dialek GT06 beda antar firmware | Log `unknown_packet_total`; alert bila >1% |
| Tanpa LBS | Posisi indoor = titik terakhir sebelum sinyal hilang |
| Jadi maintainer protokol | Whitelist device: satu merek, satu firmware saat pilot |
| Waktu habis di edge case | Timebox per milestone: lewat 2× estimasi → balik ke Traccar |
