# syntax=docker/dockerfile:1.7
#
# Multi-stage build: frontend (Vite) → Go binary (with the UI embedded) →
# lean Ubuntu runtime with FFmpeg + VAAPI/QSV/NVENC user-space libraries.

ARG GO_VERSION=1.24
ARG NODE_VERSION=22

# ---------- 1. frontend ----------
FROM node:${NODE_VERSION}-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---------- 2. Go binary ----------
FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
ARG COMMIT=unknown
# Empty = stamped with the build time (UTC) automatically.
ARG BUILD_DATE=""
# Compiled plugin modules (xcaddy-style). Empty = the standard build
# (cmd/kyberforge: core + ffmpeg). Otherwise a space-separated list of
# module[@version] passed to kfbuild as --with flags, e.g.
#   --build-arg KF_MODULES="github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg github.com/novapixel1010/kyberforge/runner/plugin/lz4"
ARG KF_MODULES=""
RUN set -e; \
    BUILD_DATE="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"; \
    if [ -z "$KF_MODULES" ]; then \
      CGO_ENABLED=0 go build -trimpath -buildvcs=false \
        -ldflags "-s -w \
          -X github.com/novapixel1010/kyberforge/internal/version.Version=${VERSION} \
          -X github.com/novapixel1010/kyberforge/internal/version.Commit=${COMMIT} \
          -X github.com/novapixel1010/kyberforge/internal/version.BuildDate=${BUILD_DATE}" \
        -o /out/kyberforge ./cmd/kyberforge; \
    else \
      set --; for m in $KF_MODULES; do set -- "$@" --with "$m"; done; \
      go run ./cmd/kfbuild build --core-dir /src --version "${VERSION}+custom" --output /out/kyberforge "$@"; \
    fi; \
    /out/kyberforge list-modules

# ---------- 3. runtime ----------
# Ubuntu 24.04's FFmpeg 6.1 is built with VAAPI, Intel QSV (oneVPL) and NVENC
# (nv-codec-headers) support, so one image covers Intel, AMD and NVIDIA GPUs.
FROM ubuntu:24.04 AS runtime
ARG TARGETARCH
# distro   = Ubuntu ffmpeg (default)
# jellyfin = jellyfin-ffmpeg7 (newer FFmpeg with extra tone-mapping/HW filters)
ARG FFMPEG_FLAVOR=distro
ARG DEBIAN_FRONTEND=noninteractive

RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        ca-certificates openssl curl tini gosu tzdata lz4 procps \
        libva2 libva-drm2 vainfo mesa-va-drivers; \
    if [ "${TARGETARCH:-amd64}" = "amd64" ]; then \
        sed -i 's/^Components: main restricted$/Components: main restricted universe multiverse/' /etc/apt/sources.list.d/ubuntu.sources || true; \
        apt-get update; \
        apt-get install -y --no-install-recommends intel-media-va-driver-non-free i965-va-driver-shaders libvpl2 libmfx-gen1.2; \
    fi; \
    if [ "$FFMPEG_FLAVOR" = "jellyfin" ]; then \
        apt-get install -y --no-install-recommends gnupg; \
        install -d -m 0755 /etc/apt/keyrings; \
        curl -fsSL https://repo.jellyfin.org/jellyfin_team.gpg.key | gpg --dearmor -o /etc/apt/keyrings/jellyfin.gpg; \
        echo "deb [signed-by=/etc/apt/keyrings/jellyfin.gpg arch=${TARGETARCH:-amd64}] https://repo.jellyfin.org/ubuntu noble main" > /etc/apt/sources.list.d/jellyfin.list; \
        apt-get update; \
        apt-get install -y --no-install-recommends jellyfin-ffmpeg7; \
        ln -sf /usr/lib/jellyfin-ffmpeg/ffmpeg /usr/local/bin/ffmpeg; \
        ln -sf /usr/lib/jellyfin-ffmpeg/ffprobe /usr/local/bin/ffprobe; \
        apt-get purge -y --auto-remove gnupg; \
    else \
        apt-get install -y --no-install-recommends ffmpeg; \
    fi; \
    rm -rf /var/lib/apt/lists/*; \
    userdel -r ubuntu 2>/dev/null || true; \
    groupadd -g 1000 kyber; \
    useradd -u 1000 -g kyber -d /config -s /usr/sbin/nologin -M kyber; \
    mkdir -p /config /tmp/unmanic /media/files /media/movies; \
    ffmpeg -hide_banner -version | head -n1; \
    ffmpeg -hide_banner -encoders 2>/dev/null | grep -E "_(vaapi|qsv|nvenc)" | awk '{print $2}' | tr '\n' ' '; echo; \
    lz4 --version

COPY --from=build /out/kyberforge /usr/local/bin/kyberforge
# UI as plain files too: custom binaries built from the module proxy with the
# kfbuild builder pattern don't embed it and fall back to KF_WEB_DIR.
COPY --from=web /src/web/dist /usr/share/kyberforge/web
COPY docker/entrypoint.sh /entrypoint.sh
# Custom root CA: set CUSTOM_CA_CERT=/certs/homelab-root.pem and mount ./certs:/certs:ro.
# The entrypoint adds it to the system store (update-ca-certificates) before
# dropping root, so internal HTTPS and public endpoints both verify.
RUN chmod 0755 /entrypoint.sh /usr/local/bin/kyberforge

ENV PUID=1000 \
    PGID=1000 \
    TZ=Etc/UTC \
    KF_MODE=serve \
    KF_ADDR=:8888 \
    KF_DATA_DIR=/config \
    KF_CACHE_DIR=/tmp/unmanic \
    # NVIDIA container runtime: expose the GPU video engines (NVENC/NVDEC).
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,video,utility \
    # Uncomment/override for Intel GPUs older than Broadwell: LIBVA_DRIVER_NAME=i965
    LIBVA_MESSAGING_LEVEL=1

EXPOSE 8888
VOLUME ["/config", "/tmp/unmanic"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD [ "$KF_MODE" = "node" ] && pgrep -x kyberforge >/dev/null || curl -fsS http://127.0.0.1:8888/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/entrypoint.sh"]
CMD []
