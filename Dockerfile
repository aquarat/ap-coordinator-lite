# Static build: modernc.org/sqlite is pure Go, so no cgo and no libc.
FROM docker.io/library/golang:1.27.3-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ap-coordinator-lite ./cmd/ap-coordinator-lite
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ap-coordinator-lite /ap-coordinator-lite
# Owned by nonroot (uid 65532) so named and anonymous volumes are writable.
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
# 8080: device inform endpoint (host-mode published). 8081: web UI (Traefik only).
EXPOSE 8080 8081
USER nonroot:nonroot
ENTRYPOINT ["/ap-coordinator-lite", "-db", "/data/ap-coordinator-lite.db"]
HEALTHCHECK --interval=30s --timeout=5s CMD ["/ap-coordinator-lite", "-healthcheck", "http://127.0.0.1:8080/healthz"]
