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
| `templates/kyberforge.html` | **new**: an optional `{{template "kyberforge" .Data}}` block that lists every KyberForge encode |

The integration is **off by default**. Without `KYBERFORGE_TOKEN`, the ingest endpoint answers
`403 ingest_disabled` and everything else behaves exactly as before.

## Setup

1. Copy your existing `templates/` (`layout.html`, `dashboard.html`, `logs.html`, `logview.html`)
   into `dashbroad/templates/`, next to `kyberforge.html`. Then build as usual (`go build`, or
   your Dockerfile).
2. Start the dashboard with a shared secret:

   ```bash
   KYBERFORGE_TOKEN=some-long-random-secret ./rip-dashboard
   ```

   | Env | Default | |
   | --- | --- | --- |
   | `KYBERFORGE_TOKEN` | *(unset = ingest off)* | Required bearer token for pushes |
   | `KYBERFORGE_STALE` | `120` | Seconds without a push before KyberForge items are hidden and a warning is shown |
   | `KYBERFORGE_ALLOW_NO_TOKEN` | — | `1` = accept pushes without a token (trusted LAN only) |

3. In KyberForge, open **Settings → About → External Dashboard Push** and:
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

Several KyberForge nodes can encode at once, but the main card shows one. To list them all, add
this line to `dashboard.html` where you want it:

```html
{{template "kyberforge" .Data}}
```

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
