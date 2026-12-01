# ADR 001 — GT06 only, stateless, no database, no UI

> **Status:** Accepted
> **Tanggal:** 2026-12-01

## Context

Ada dua jalan untuk menangani GPS tracker:

1. Pakai **Traccar** — platform penuh: 200+ protokol, web UI, database sendiri,
   reports, geofence engine.
2. Tulis **gateway kecil** yang hanya menerjemahkan satu protokol ke webhook.

Produk yang memakai gateway ini (Hansip) sudah punya backend sendiri: Laravel
dengan Postgres, consent engine, RBAC cluster, audit, dan push notification.
Semua data lokasi harus tinggal di sana karena consent dan audit melekat pada
backend.

## Decision

Gateway ini **hanya** melakukan satu hal: GT06 TCP → JSON webhook.

| Aspek | Keputusan |
|---|---|
| Protokol | GT06/Concox saja di v0.1. H02 dan JT808 direncanakan, bukan sekarang |
| Database | **Tidak ada database server** |
| State | Konfigurasi di-cache sebagai satu file JSON; koneksi dan perintah tertunda di memory |
| UI | Tidak ada |
| Source of truth | Backend pemanggil, bukan gateway |
| Keputusan bisnis | Tidak ada. Gateway hanya mengirim fakta |

## Alternatives Considered

### Pakai Traccar apa adanya

- Pros: nol hari engineering, 200 protokol, sudah teruji 10 tahun.
- Cons: JVM ~300MB; Traccar jadi sumber kebenaran data yang seharusnya milik
  backend; consent/RBAC/audit harus dijahit di jalur baca; mengganti gateway
  nanti = migrasi besar.
- Rejected: alasan utamanya bukan RAM, tapi kepemilikan data.

### Traccar sebagai gateway forward-only

- Pros: tetap memakai decoder matang, backend tetap pemilik data.
- Cons: Traccar tidak bisa downsampling custom, agregasi trip, atau menandai
  fakta fence dalam format webhook kita; tetap ada JVM dan DB operasional yang
  tidak dipakai.
- Rejected untuk jangka panjang. **Dipakai sementara** saat pilot, dengan
  translator di backend agar pipeline identik.

### Gateway dengan SQLite

- Pros: antrean tahan restart, bisa simpan posisi saat backend down.
- Cons: driver, migrasi, skema, backup, risiko korup — untuk kebutuhan yang
  belum terbukti.
- Rejected. Kalau nanti butuh durability, pakai spool file append-only (JSONL),
  bukan database.

### Gateway multi-protokol sejak awal

- Pros: tidak perlu ganti nama/arsitektur nanti.
- Cons: setiap protokol punya dialek dan edge case; menambah permukaan bug
  sebelum satu protokol pun terbukti.
- Rejected. Nama `tracker2json` sengaja netral protokol agar penambahan nanti
  tidak memaksa rename.

## Consequences

- Gateway bisa di-restart kapan saja tanpa kehilangan data berharga.
- Device yang reconnect akan mengirim ulang buffer-nya sendiri (S700 punya
  buffer 1500 posisi).
- Perintah yang tertunda hilang saat restart — backend harus siap retry.
- Tidak ada query historis di gateway. Playback dan laporan = kerjaan backend.
- Deployment sederhana: satu binary atau satu container, tanpa volume kecuali
  cache config.
