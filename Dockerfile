# syntax=docker/dockerfile:1.7
FROM golang:1.25-alpine AS build
ARG VERSION=dev
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/tracker2json ./cmd/tracker2json
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" \
    -o /out/mockreceiver ./cmd/mockreceiver
RUN mkdir -p /out/cache && touch /out/cache/.keep

FROM gcr.io/distroless/static-debian12:nonroot AS mockreceiver
COPY --from=build /out/mockreceiver /mockreceiver
EXPOSE 9000
ENTRYPOINT ["/mockreceiver"]

FROM gcr.io/distroless/static-debian12:nonroot AS gateway
COPY --from=build /out/tracker2json /tracker2json
# The nonroot user must own the cache directory before a named volume is
# mounted over it, otherwise the atomic cache write fails.
COPY --from=build --chown=65532:65532 /out/cache/ /var/lib/tracker2json/
USER 65532:65532
EXPOSE 5023
HEALTHCHECK --interval=30s --timeout=3s --start-period=30s CMD ["/tracker2json", "healthcheck"]
ENTRYPOINT ["/tracker2json"]
