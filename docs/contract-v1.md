# Contract v1 — Gateway ↔ Backend

> **Status:** Proposed
> **Tanggal:** 2026-12-01
> **Authoritative source:** repo backend (`hansip`),
> `specs/hansip/api/gps-gateway-contract.md`. Salinan ini untuk implementasi
> gateway. Perubahan kontrak wajib disinkronkan ke dua tempat.
>
> **Sync note (2026-12-02):** source hansip sudah memuat §5 (config pull) dan
> §6 (push invalidation); HMAC command API ada di kedua salinan. Source tetap
> memuat §9 fase Traccar yang tidak relevan untuk implementasi gateway.
> Perubahan 2026-12-02: event `geofence_enter`/`geofence_exit` dihapus dari
> gateway; backend menurunkan transisi dari `fence.inside`. Source hansip
> perlu disamakan.

## 1. Versi

- Kontrak berversion `v1`, prefix `/api/gps/v1/`.
- Breaking change → `v2` berdampingan; `v1` didepresiasi minimum 1 rilis mayor.
- Field baru selalu opsional; field lama tidak dihapus di versi yang sama.
- Setiap payload menyertakan `contract_version`. Versi tak dikenal → `426` + log,
  bukan diam.

## 2. Auth: HMAC per request

Mengikuti pola HMAC service-to-service yang sudah dipakai di repo backend.

```
X-Gps-Timestamp: <unix detik>
X-Gps-Signature: HMAC-SHA256(secret, timestamp + "." + raw_body_hex)
```

| Aturan | Nilai |
|---|---|
| Secret | `GPS_INGEST_SECRET`, sama di kedua sisi, beda per env |
| Clock skew | ±300 detik; di luar itu `401` |
| Body kosong | HMAC atas `timestamp + "."` |
| Rotation | manual per env; downtime ingest ±1 menit diterima |

Envelope respons backend: `{ "error": bool, "message": string, "data": ... }`.

## 3. Jalur posisi rutin

```
POST /api/gps/v1/positions
```

Satu posisi per request. Gateway **tidak** batch (lihat ADR 002).

```json
{
  "contract_version": "v1",
  "imei": "864789012345678",
  "msg_serial": 1234,
  "device_at": "2026-12-01T02:14:30Z",
  "received_at": "2026-12-01T02:14:33Z",
  "lat": -6.229745,
  "lon": 106.829034,
  "speed_kmh": 0,
  "heading": null,
  "ignition": false,
  "battery_v": 12.4,
  "gps_fix": true,
  "satellites": 8,
  "trip_id": null,
  "motion": "parked",
  "fence": {
    "fence_id": "uuid-fence",
    "inside": true,
    "distance_m": 42.5
  },
  "config_version": "sha256:ab12…"
}
```

| Field | Wajib | Keterangan |
|---|---|---|
| `imei` | Ya | IMEI tak dikenal → `404`; gateway naikkan `unknown_imei_total` |
| `msg_serial` | Ya | Idempotensi `(imei, msg_serial)`. Duplikat → `200` + `duplicate:true` |
| `device_at` | Ya | Waktu device (bisa drift). Disimpan apa adanya |
| `lat`/`lon` | Ya | `gps_fix=false` → boleh `null` |
| `speed_kmh` | Ya | 0 saat parkir |
| `ignition` | Ya | Status ACC |
| `battery_v` | Tidak | Bila device melapor |
| `trip_id` | Tidak | Diisi bila gateway menghitung trip (v0.2+) |
| `motion` | Tidak | `parked` \| `moving` |
| `fence` | Tidak | **Fakta geometri**, bukan keputusan. `{fence_id, inside, distance_m?}`. `distance_m` hanya untuk circle; polygon boleh omit. `null` bila config tak tersedia |
| `config_version` | Tidak | Versi config yang dipakai saat menghitung `fence` |

Respons sukses: `200 { error:false, data:{ accepted:true, duplicate:false } }`.
Saat Redis buffer aktif, `duplicate:false` berarti "diterima ke buffer", **bukan**
jaminan baris baru: dedupe `(imei, msg_serial, device_at)` terjadi saat flush.
Retry tetap aman; backend tidak boleh menganggap `duplicate:false` sebagai
bukti insert final.

`fence: null` berarti gateway tidak punya config — backend wajib menghitung
sendiri, bukan menganggap "di dalam".

Retry gateway: 1s → 5s → 30s, maks 3x. Setelah itu `forward_failed_total`.

## 4. Jalur event penting

```
POST /api/gps/v1/events
```

Tidak lewat antrean batch. Lihat ADR 002.

```json
{
  "contract_version": "v1",
  "event_id": "uuid-dari-gateway",
  "imei": "864789012345678",
  "type": "sos_button",
  "occurred_at": "2026-12-01T02:14:35Z",
  "lat": -6.229801,
  "lon": 106.829512,
  "fence_id": null,
  "payload": { "alarm_code": 1 }
}
```

| `type` | Prioritas |
|---|---|
| `sos_button` | Tertinggi |
| `tamper` | Tinggi |
| `low_battery` | Normal |

Gateway hanya mengirim event yang berasal dari device. Transisi
`geofence_enter`/`geofence_exit` **tidak** dipancarkan gateway: backend
menurunkannya dari `fence.inside` + `fence.fence_id` pada stream posisi.
Ini menjaga ADR 003: gateway mengirim fakta, backend memutuskan alert.

Idempotensi: `event_id` unik di sisi gateway.

## 5. Config: pull + cache

```
GET /api/gps/v1/config
```

Gateway menarik snapshot read-only. Backend yang meng-resolve fence mana yang
berlaku untuk tiap device — gateway tidak tahu konsep default vs override.

```json
{
  "contract_version": "v1",
  "config_version": "sha256:ab12…",
  "generated_at": "2026-12-01T10:00:00Z",
  "devices": [
    {
      "imei": "864789012345678",
      "cluster_id": "uuid",
      "fence": {
        "fence_id": "uuid-circle",
        "type": "circle",
        "center_lat": -6.2297,
        "center_lon": 106.8290,
        "radius_m": 500
      }
    },
    {
      "imei": "864789012345679",
      "cluster_id": "uuid",
      "fence": {
        "fence_id": "uuid-polygon",
        "type": "polygon",
        "points": [
          { "lat": -6.2280, "lon": 106.8270 },
          { "lat": -6.2280, "lon": 106.8310 },
          { "lat": -6.2320, "lon": 106.8310 },
          { "lat": -6.2320, "lon": 106.8270 }
        ]
      }
    }
  ]
}
```

Aturan fence:

| Aspek | Nilai |
|---|---|
| Tipe | `circle` atau `polygon`; satu fence per device, tidak campuran |
| Tanpa `type` | Diperlakukan `circle` (kompatibilitas config lama) |
| Circle | `center_lat`, `center_lon`, `radius_m`; haversine |
| Polygon | `points` 3–200, urutan bebas, tertutup implisit |
| Tepi/verteks | Titik tepat di tepi atau verteks = **di dalam** (toleransi ~1e-8 derajat) |
| Invalid | Config ditolak utuh, snapshot lama dipertahankan, fail-closed bila belum ada cache |

| Aturan | Nilai |
|---|---|
| Auth | HMAC sama seperti ingest |
| Polling | tiap 5 menit, dengan jitter ±30 detik (hindari thundering herd) |
| Hemat bandwidth | `If-None-Match: <config_version>` → `304` bila tidak berubah |
| Cache | tulis atomik ke `/var/lib/tracker2json/config.json` |
| Start tanpa cache & backend down | **fail-closed**: tolak semua IMEI, `config_missing_total` |
| Config basi >30 menit | tetap jalan, naikkan `config_stale_total` |
| `fence` null untuk device | gateway kirim `fence: null`, backend hitung sendiri |

`config_version` = hash isi config, bukan timestamp. Dua config identik =
versi sama, tidak memicu reload. Backend wajib mengubah versi bila daftar
device **atau geometri fence** berubah.

## 6. Push invalidation

Backend memicu reload segera setelah perubahan fence/device, tanpa menunggu
polling.

```
POST /api/v1/config/reload
X-Gps-Timestamp / X-Gps-Signature
```

Body (opsional):

```json
{ "config_version": "sha256:ab12…" }
```

Sifat:

| Aspek | Nilai |
|---|---|
| Semantik | **Sinkron** — gateway fetch ulang lalu balas hasilnya (timeout 5 detik) |
| `config_version` dikirim | Bila sama dengan yang dipegang gateway → `refreshed:false, reason:up_to_date`, tanpa fetch |
| Rate limit | 10/menit per sumber; lebih dari itu `429` |
| Gagal fetch | Config lama dipertahankan, balas `503` + `using_cached:true` |
| Atomisitas | Config baru di-validate dulu, baru pointer di-swap. Ingest tidak boleh terhenti |
| Idempotensi | Memanggil dua kali aman |

Respons:

```json
{ "error": false, "data": { "refreshed": true, "config_version": "sha256:ab12…", "devices": 42 } }
```

```json
{ "error": false, "data": { "refreshed": false, "reason": "up_to_date" } }
```

```json
{ "error": true, "message": "backend_unreachable", "data": { "using_cached": true } }
```

Sisi backend: panggil **setelah commit** (queue job), retry 3x dengan backoff,
catat kegagalan. Kalau gagal total, polling 5 menit tetap menyusul — push ini
optimisasi, bukan satu-satunya jalur.

Multi-instance: push dikirim ke URL gateway yang dikonfigurasi (satu). Instance
lain mengejar lewat polling. Jangan simpan daftar URL gateway di backend untuk
v0.1 — itu state yang harus dijaga tanpa manfaat.

## 7. Command API (backend → gateway)

```
POST http://<gateway>:8080/api/v1/commands/{imei}
X-Gps-Timestamp / X-Gps-Signature (HMAC sama, secret sama)
```

```json
{ "command": "set_interval", "params": { "seconds": 30 }, "request_id": "uuid" }
```

| `command` | `params` |
|---|---|
| `set_interval` | `{ seconds: 10 \| 30 \| 300 }` |
| `sleep` | `{}` |
| `wake` | `{}` |
| `locate_now` | `{}` |
| `reboot` | `{}` |

Device offline → `202` + `delivered:false`; perintah diantar saat reconnect,
TTL 10 menit. Lewat TTL → dibuang, `command_expired_total`.

## 8. Observability

Tanpa auth, bind internal:

| Endpoint | Isi |
|---|---|
| `GET /health` | `{"status":"ok"}` bila listener hidup |
| `GET /metrics` | Prometheus |

Metrik wajib:

| Metrik | Arti |
|---|---|
| `connections_active` | Koneksi device aktif |
| `positions_total` | Posisi terkirim |
| `events_total{type}` | Event per jenis |
| `forward_failed_total` | Gagal kirim ke backend |
| `unknown_imei_total` | IMEI di luar allowlist |
| `unknown_packet_total` | Packet type tak dikenal |
| `config_stale_total` | Config lebih tua dari 30 menit |
| `config_missing_total` | Start tanpa config |
| `command_pending` | Perintah menunggu device reconnect |
| `command_expired_total` | Perintah lewat TTL |

`unknown_packet_total > 1%` → alert: dialek firmware tidak dikenal.
