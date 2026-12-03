# ---- build ----
FROM golang:1.23.4-alpine3.21 AS build
WORKDIR /src
COPY go.mod ./
# all .go files: main.go plus kyberforge.go (KyberForge push ingest)
COPY *.go ./
COPY templates ./templates
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /rip-dashboard .

# ---- run ----
FROM alpine:3.21
COPY --from=build /rip-dashboard /usr/local/bin/rip-dashboard

# Defaults match the volume paths in docker-compose.yml
ENV LISTEN=:8085 \
    RIP_ROOT=/data/rip \
    LOG_DIR=/data/logs

# Not root. docker-compose.yml overrides this with your own UID:GID.
USER 1000:1000
EXPOSE 8085
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
  CMD wget -qO /dev/null http://127.0.0.1:8085/api/status || exit 1
ENTRYPOINT ["/usr/local/bin/rip-dashboard"]
