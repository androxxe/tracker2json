# Distribution

> **Status:** Proposed
> **Tanggal:** 2026-12-01

## Tiga jalur

| Jalur | Untuk siapa | Isi |
|---|---|---|
| GitHub Release | pengguna binary langsung | `tar.gz` per OS+arch, checksum |
| Container image | mayoritas, termasuk backend yang memakai | `ghcr.io/androxxe/tracker2json` |
| `docker-compose.yml` di repo | mencoba cepat | gateway + mock receiver |

## Registry: GHCR

| | GHCR | Docker Hub |
|---|---|---|
| Pull limit publik | tidak ada | anonim dibatasi per IP |
| Auth CI | `GITHUB_TOKEN` yang sudah ada | secret terpisah |
| Discoverability | lebih rendah | lebih tinggi |

GHCR sebagai primary. Docker Hub hanya kalau ada permintaan nyata — mirror
menambah pekerjaan tanpa manfaat di fase ini.

Tag:

```
ghcr.io/androxxe/tracker2json:v0.1.0
ghcr.io/androxxe/tracker2json:v0.1
ghcr.io/androxxe/tracker2json:latest
ghcr.io/androxxe/tracker2json@sha256:...
```

Multi-arch: `linux/amd64`, `linux/arm64`.

## GitHub Release

Satu tag `v*` → GoReleaser menghasilkan:

| Artefak | Target |
|---|---|
| `tracker2json_<ver>_linux_amd64.tar.gz` | VPS umum |
| `..._linux_arm64.tar.gz` | VPS ARM / Raspberry Pi |
| `..._darwin_amd64.tar.gz`, `..._darwin_arm64.tar.gz` | dev Mac |
| `..._windows_amd64.zip` | dev Windows |
| `checksums.txt` | verifikasi |

Opsional tapi layak untuk proyek yang menyentuh data lokasi: SBOM (`syft`) dan
signature `cosign` keyless.

## Image

| Item | Nilai |
|---|---|
| Base | `scratch` atau `gcr.io/distroless/static` |
| Ukuran target | < 20MB |
| User | non-root |
| CA certs | wajib (TLS ke backend) |
| Healthcheck | `GET :8080/health` |
| Signal | SIGTERM → tutup listener, drain koneksi |
| Timezone | jangan bake; `TZ` via env |

Port:

| Port | Isi | Eksposur |
|---|---|---|
| `5023` | GT06 device listener | publik |
| `8080` | command API, health, metrics | **internal saja** |

## docker-compose di repo ini

Contoh standalone, tanpa dependency:

```yaml
services:
  gateway:
    image: ghcr.io/androxxe/tracker2json:v0.1.0
    ports:
      - "5023:5023"
    environment:
      GPS_BACKEND_URL: "https://backend.example"
      GPS_INGEST_SECRET: "${GPS_INGEST_SECRET}"
      GPS_CONFIG_CACHE: /var/lib/tracker2json/config.json
    volumes:
      - tracker2json-cache:/var/lib/tracker2json
    # 8080 sengaja tidak dipublish

volumes:
  tracker2json-cache:
```

## Integrasi backend

Backend memakai image, **bukan** build dari source. Pin digest, bukan tag:

```yaml
gps-gateway:
  image: ghcr.io/androxxe/tracker2json@sha256:<digest>
  environment:
    GPS_BACKEND_URL: http://hansip
    GPS_INGEST_SECRET: ${GPS_INGEST_SECRET}
```

Alasan pin digest: tag `latest` bisa bergerak, deploy jadi tidak deterministik.

## CI

| Trigger | Aksi |
|---|---|
| PR | `gofmt`, `go vet`, fuzz, `govulncheck`, `go test -race`, `go build` |
| push `main` | build image `:edge` (tanpa release) |
| tag `v*` | GoReleaser: binaries + image multi-arch + checksum (+ SBOM/cosign) |

Versi aplikasi (`v0.1.0`) dan versi kontrak (`v1`) bergerak terpisah.

## File distribusi

| File | Isi | Status |
|---|---|---|
| `.goreleaser.yaml` | matrix build, arsip, checksum | ada |
| `Dockerfile` | multi-stage, distroless, non-root | ada |
| `docker-compose.yml` | contoh standalone + mock receiver | ada |
| `.github/workflows/ci.yml` | vet + test + build | ada |
| `.github/workflows/release.yml` | tag → goreleaser + buildx | ada |
