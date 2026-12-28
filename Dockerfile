# syntax=docker/dockerfile:1

# ---- build -----------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/server .

# Data directory owned by the distroless "nonroot" user (65532).
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 700 /out/data

# ---- runtime ---------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="mywhoosh2garmin" \
      org.opencontainers.image.description="Syncs MyWhoosh activities to Garmin Connect, with a small web dashboard" \
      org.opencontainers.image.licenses="GPL-3.0-only"

COPY --from=build /out/server /server
COPY --from=build --chown=65532:65532 /out/data /data

ENV DATA_DIR=/data \
    LISTEN_ADDR=:8080 \
    SYNC_INTERVAL=30m \
    SYNC_DAYS=10

USER 65532:65532
VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/server", "healthcheck"]

ENTRYPOINT ["/server"]
