# rip-dashboard + KyberForge ingest

This folder is **rip-dashboard** (your existing `main.go` and `go.mod`) with an optional ingest
endpoint added. KyberForge **pushes** its queue to the endpoint, so the dashboard never polls
KyberForge. It is kept separate from the KyberForge code base on purpose: it is its own Go module
(`module rip-dashboard`, `go 1.19`) and is not built by KyberForge's `go build ./...`.

## What changed

| File | Change |
| --- | --- |
| `go.mod` | unchanged |
| `main.go` | 5 small edits, each marked `// KyberForge`: a `KyberForge` field on `Status`, one `mergeKyberForge(...)` call at the end of `buildStatus`, the route, a startup log line, and `page()` also parsing `templates/kyberforge.html` |
| `kyberforge.go` | **new**: the `POST /api/kyberforge/ingest` handler, the payload types (schema `kyberforge.dashboard.v1`) and the merge logic |
| `templates/kyberforge.html` | **new**: the KyberForge section (other concurrent encodes and a status line) |
| `templates/dashboard.html` | one line added after the Encoding panel: `{{template "kyberforge" .}}` |
| `docker/Dockerfile` | `COPY *.go ./` instead of `COPY main.go ./`, so `kyberforge.go` is built too |
| `docker/docker-compose.yml` | `build:` section, plus commented-out `KYBERFORGE_TOKEN` / `KYBERFORGE_STALE` |
| `docker/Dockerfile.dockerignore` | renamed from `docker/.dockerignore`, which Docker never read with this layout |

The integration is **off by default**. Without `KYBERFORGE_TOKEN`, the ingest endpoint answers
`403 ingest_disabled` and everything else behaves exactly as before.

## Build & run (Docker)

From the `dashbroad/` folder:

```bash
docker compose -f docker/docker-compose.yml build
docker compose -f docker/docker-compose.yml up -d
```

Or without Compose:

```bash
docker build -f docker/Dockerfile -t rip-dashboard:latest .
```

The build context must be `dashbroad/`, because the Dockerfile copies `go.mod`, **all `*.go` files**
(`main.go` and `kyberforge.go`) and `templates/`. `docker/Dockerfile.dockerignore` is the ignore
file BuildKit uses for that Dockerfile.

Without Docker: `go build -o rip-dashboard .` in this folder.

## Turn on KyberForge push (optional)

1. In `docker/docker-compose.yml`, uncomment `KYBERFORGE_TOKEN` (and optionally
   `KYBERFORGE_STALE`), set a long random secret, then `up -d` again.

   | Env | Default | |
   | --- | --- | --- |
   | `KYBERFORGE_TOKEN` | *(unset = ingest off)* | Required bearer token for pushes |
   | `KYBERFORGE_STALE` | `120` | Seconds without a push before KyberForge items are hidden and a warning is shown |
   | `KYBERFORGE_ALLOW_NO_TOKEN` | — | `1` = accept pushes without a token (trusted LAN only) |

2. In KyberForge, open **Settings → About → External Dashboard Push** and:
   - turn it on
   - set the base URL to `http://rip:8085` (or `https://movierip.example.com/`)
   - set the same token
   - press **Test Push**. You should see `delivered · HTTP 200 OK`. Otherwise the card shows the
     exact HTTP status or connection error.

## How KyberForge jobs appear

The pushed snapshot is merged into the data your current templates already render, so nothing
else has to change:

| KyberForge | Dashboard |
| --- | --- |
| `waiting_to_encode` | **Queue**. Files already listed from `watch/` (same file name or key) are not duplicated. |
| `encoding` | **Encoding + Progress** when `encode.sh` isn't encoding. Message: `KyberForge · encoding on <node>`; percent, ETA and stall detection fill the existing progress fields. A `watch/` file that KyberForge is encoding is removed from the Queue. |
| `completed` | **Finished**, with KyberForge's note (codec, size change) and node. Respects **Clear** and `KEEP_DAYS`. |
| `failed` | **Problems**, with KyberForge's explicit error. Respects **Clear**. |

Each KyberForge item carries `key` (the file name without its extension), so **real names typed in
`names.json` apply to KyberForge's items too**.

Several KyberForge nodes can encode at once. The Encoding panel shows one, and the **KyberForge**
section right below it (`{{template "kyberforge" .}}` in `dashboard.html`) lists the others with
their node, progress and ETA, plus a status line (last update, waiting and encoding counts, nodes
online). Until KyberForge has pushed, the section renders nothing.

`/api/status` also includes the full KyberForge view under `"kyberforge"`: every encode with stage,
percent, ETA, node and worker, plus nodes, stats and `last_push` / `stale`.

## Responses

| Situation | Status | Body |
| --- | --- | --- |
| Accepted | 200 | `{"ok":true,"schema":"kyberforge.dashboard.v1","received":{"waiting":1,"encoding":2,"completed":4,"failed":1}}` |
| Ingest off | 403 | `{"code":"ingest_disabled","message":"KyberForge ingest is off on this dashboard: set KYBERFORGE_TOKEN …"}` |
| Wrong or missing token | 401 | `{"code":"unauthorized","message":"missing or wrong bearer token …"}` |
| Not JSON / too large / wrong schema | 400 / 413 / 400 | `bad_json` / `payload_too_large` / `unsupported_schema` |

These match KyberForge's error shape (`code`, `message`, `error`, `status`), so the Test Push button
shows them verbatim. The full payload schema is documented in
[`../api/README.md`](../api/README.md#outbound-webhook-schema-kyberforgedashboardv1).
