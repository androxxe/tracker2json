# ADR 003 — Konfigurasi dari backend (pull + cache + push invalidation)

> **Status:** Accepted
> **Tanggal:** 2026-12-01

## Context

Gateway butuh dua hal untuk bekerja:

1. **Allowlist IMEI** — device mana yang boleh dilayani.
2. **Fence** — pusat dan radius, untuk menghitung fakta "di dalam / di luar".

Fence **berbeda per cluster** (satu perumahan beda luas dengan perumahan lain),
sehingga konfigurasi tidak bisa statis.

Data ini sudah ada di backend (`gps_devices`, `clusters`, `gps_geofences`).

## Decision

**Pull read-only + cache lokal + push invalidation.** Gateway tidak pernah
menulis konfigurasi.

| Aspek | Keputusan |
|---|---|
| Arah data | Backend → gateway saja |
| Transport | `GET /api/gps/v1/config` (HMAC) |
| Frekuensi | polling 5 menit + jitter ±30 detik |
| Hemat | `If-None-Match: <config_version>` → `304` |
| Cache | file JSON tunggal, tulis atomik, `/var/lib/tracker2json/config.json` |
| Push | `POST /api/v1/config/reload` setelah backend commit perubahan |
| Resolve fence | **Backend** — gateway terima satu fence efektif per device |
| Saat config tidak ada | fail-closed: tolak semua IMEI |

## Kenapa bukan file config statis

Fence per cluster berarti setiap cluster baru atau perubahan radius menuntut
edit file + reload di gateway. Itu salinan tabel backend yang pasti drift.
Menyalin data yang sudah punya rumah = dua sumber kebenaran.

## Kenapa bukan CRUD di gateway

Kalau gateway punya endpoint tulis untuk fence, ada dua penulis untuk satu data.
Konflik, audit ganda, dan validasi terduplikasi. Gateway tetap pembaca.

## Kenapa push invalidation, padahal sudah polling

Polling 5 menit berarti admin mengubah radius lalu menunggu sampai 5 menit
sampai berlaku. Untuk radius fence itu bisa diterima, tapi membingungkan saat
uji coba: "sudah saya ubah, kok masih alert?".

Push membuat perubahan berlaku segera, sementara polling tetap menjadi jaring
pengaman bila push gagal.

Sifat push:

- **Sinkron**: gateway fetch ulang lalu balas hasil (timeout 5 detik), supaya
  backend tahu berhasil atau tidak.
- **Opsional secara fungsi**: kalau gagal, polling menyusul. Push tidak boleh
  menggagalkan transaksi CRUD di backend.
- **Idempoten**: boleh dipanggil berkali-kali.
- **Rate limited**: 10/menit.
- **Atomik**: config baru divalidasi dulu, pointer di-swap; ingest tidak berhenti.

`config_version` adalah hash isi config, bukan timestamp — dua config identik
tidak memicu reload.

## Fence saat ini: batas cluster saja

v0.1 memakai **satu fence per cluster** (pusat dari `clusters.lat/lon`, radius
di `gps_geofences`). Warga **tidak** bisa menggeser zona.

Skema tetap menyediakan `gps_geofences.device_id` (nullable) untuk override per
motor di masa depan, tapi tidak dipakai dan tidak ada UI-nya. Backend tetap
meng-resolve sehingga gateway tidak perlu berubah bila override diaktifkan.

Konsekuensi yang diterima: warga yang bekerja malam (misal ojol) akan memicu
alert saat keluar cluster pada 00–06. Ini dicatat sebagai batasan v0.1 dan harus
ditulis di release notes, bukan ditemukan sendiri oleh pilot.

## Menangani config basi

Gateway menyertakan `config_version` di setiap payload posisi. Backend
membandingkan dengan versi terbarunya:

- Cocok → pakai fakta fence dari gateway.
- Beda → backend hitung ulang sendiri, naikkan `fence_config_stale_total`.

Dengan begitu, fence yang baru diubah tidak menghasilkan alert salah hanya
karena gateway belum refresh.

## Alternatives Considered

### Backend push seluruh config ke gateway

- Pros: perubahan instan.
- Cons: butuh state di backend tentang gateway mana yang hidup; payload besar
  lewat webhook yang seharusnya untuk data posisi; gateway jadi penerima pasif
  yang harus memvalidasi kiriman.
- Rejected: push invalidation memberi manfaat yang sama dengan permukaan lebih
  kecil.

### Gateway membaca database backend langsung

- Pros: selalu segar.
- Cons: mengikat gateway ke skema internal backend; kredensial DB bocor ke
  service lain; migrasi backend bisa mematikan gateway.
- Rejected.

## Consequences

- Backend wajib menambah endpoint config + reload (pekerjaan backend, bukan
  gateway).
- Gateway wajib punya volume kecil untuk cache config, atau menerima start
  fail-closed setelah restart saat backend down.
- Perubahan fence punya dua jalur propagasi; keduanya harus diuji.

## Update 2026-12-03 — polygon

Kontrak config sekarang mendukung `type: circle` atau `type: polygon` per
device. Circle tetap haversine; polygon memakai ray casting even-odd dengan
tepi/verteks inclusive. Gateway hanya menghitung fakta `inside`; keputusan
alert tetap di backend. Field tanpa `type` tetap dibaca sebagai circle untuk
kompatibilitas config lama.
