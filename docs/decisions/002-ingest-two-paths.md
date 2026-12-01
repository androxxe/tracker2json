# ADR 002 — Dua jalur ingest, tanpa batch di gateway

> **Status:** Accepted
> **Tanggal:** 2026-12-01

## Context

Gateway menerima puluhan sampai ratusan frame per detik. Ada dua jenis data
dengan kebutuhan latency yang berlawanan:

- **Posisi rutin** — nilainya kecil, telat 1 detik tidak apa-apa.
- **Event keselamatan** — breach fence, tombol SOS fisik, tamper. Telat 1 detik
  bisa berarti motor sudah 20 meter lebih jauh.

Menyamakan perlakuan keduanya akan membuat salah satu kalah.

## Decision

Dua endpoint terpisah, dua sifat berbeda.

| Jalur | Endpoint | Sifat |
|---|---|---|
| Posisi rutin | `POST /api/gps/v1/positions` | Boleh antre, boleh telat ~1 detik |
| Event penting | `POST /api/gps/v1/events` | Langsung proses, tanpa antrean |

Gateway **tidak** melakukan batching. Setiap posisi dikirim sebagai satu request.

## Kenapa tidak batch di gateway

Angka di 1.000 device, interval 30 detik:

| Metrik | Tanpa batch | Batch 500ms |
|---|---|---|
| Request ke backend | 33/detik | ~2/detik |
| Baris DB/detik | 33 | 33 (sama) |
| Latency tambahan | 0 | 200–500ms |

33 request/detik bukan bottleneck. Yang berat adalah 33 insert terpisah ke
Postgres — dan itu diselesaikan di backend dengan buffer (Redis) + batch insert,
tanpa menambah latency dan tanpa menambah kompleksitas gateway.

Kalau batching dipasang di gateway, manfaatnya cuma mengurangi HTTP yang belum
masalah, tapi menambah: buffer, timer flush, retry per batch, dan kehilangan N
posisi sekaligus saat satu batch gagal.

## Kenapa dua jalur wajib

Kalau event lewat antrean yang sama dengan posisi:

- Breach bisa tertahan di belakang 100 posisi lain.
- Retry batch bisa mengulang event yang sudah diproses (butuh idempotensi lebih
  rumit).
- Prioritas tidak bisa dinaikkan saat ramai — justru saat paling ramai (banyak
  motor bergerak) event paling tertahan.

## Consequences

- Backend wajib menangani dua endpoint dengan perlakuan berbeda. Endpoint posisi
  boleh `LPUSH` lalu balas cepat; endpoint event harus memproses inline.
- Gateway punya dua worker pool terpisah agar event tidak pernah mengantre di
  belakang posisi.
- Idempotensi: posisi pakai `(imei, msg_serial)`, event pakai `event_id`.
- Kalau nanti device >5.000 dan HTTP jadi bottleneck terukur, batching
  dipertimbangkan ulang — dengan data, bukan dugaan.
