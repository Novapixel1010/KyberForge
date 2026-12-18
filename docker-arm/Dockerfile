# syntax=docker/dockerfile:1.7
#
# KyberForge for Apple silicon (M1/M2/M3/M4) and other ARM64 hosts.
#
# Build from THIS folder (the build context is the repository root, see
# docker-compose.yml):
#
#   cd docker-arm
#   docker compose build
#
# or without Compose, from the repository root:
#
#   docker build --platform linux/arm64 -f docker-arm/Dockerfile -t kyberforge:arm64 .
#
# Differences from the main ../Dockerfile:
#   - linux/arm64 only; no Intel QSV / NVIDIA packages or environment.
#   - No /dev/dri device: Docker Desktop on macOS runs containers in a Linux
#     VM without GPU access (VideoToolbox is not available inside it), so
#     FFmpeg encodes on the CPU. Plugins configured for VAAPI/QSV/NVENC fall
#     back to software (or fail with an explicit reason if fallback is off).

ARG GO_VERSION=1.24
ARG NODE_VERSION=22

# ---------- 1. frontend (built natively, platform-independent output) ----------
FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---------- 2. Go binary (cross-compiled for the target, no cgo) ----------
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
ARG COMMIT=unknown
# Empty = stamped with the build time (UTC) automatically.
ARG BUILD_DATE=""
RUN BUILD_DATE="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"; \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-arm64} go build -trimpath -buildvcs=false \
      -ldflags "-s -w \
        -X github.com/novapixel1010/kyberforge/internal/version.Version=${VERSION} \
        -X github.com/novapixel1010/kyberforge/internal/version.Commit=${COMMIT} \
        -X github.com/novapixel1010/kyberforge/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/kyberforge ./cmd/kyberforge

# ---------- 3. runtime (arm64 Ubuntu + FFmpeg, CPU encoding) ----------
FROM ubuntu:24.04 AS runtime
ARG DEBIAN_FRONTEND=noninteractive
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        ca-certificates openssl curl tini gosu tzdata lz4 procps ffmpeg; \
    rm -rf /var/lib/apt/lists/*; \
    userdel -r ubuntu 2>/dev/null || true; \
    groupadd -g 1000 kyber; \
    useradd -u 1000 -g kyber -d /config -s /usr/sbin/nologin -M kyber; \
    mkdir -p /config /tmp/unmanic /media/files /media/movies; \
    ffmpeg -hide_banner -version | head -n1; \
    ffmpeg -hide_banner -encoders 2>/dev/null | grep -E " lib(svtav1|x264|x265) " | awk '{print $2}' | tr '\n' ' '; echo

COPY --from=build /out/kyberforge /usr/local/bin/kyberforge
COPY --from=web /src/web/dist /usr/share/kyberforge/web
COPY docker/entrypoint.sh /entrypoint.sh
RUN chmod 0755 /entrypoint.sh /usr/local/bin/kyberforge

ENV PUID=1000 \
    PGID=1000 \
    TZ=Etc/UTC \
    KF_MODE=node \
    KF_ADDR=:8888 \
    KF_DATA_DIR=/config \
    KF_CACHE_DIR=/tmp/unmanic

EXPOSE 8888
VOLUME ["/config", "/tmp/unmanic"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD [ "$KF_MODE" = "node" ] && pgrep -x kyberforge >/dev/null || curl -fsS http://127.0.0.1:8888/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/entrypoint.sh"]
CMD []
