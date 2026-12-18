# KyberForge API

This document covers KyberForge's REST API, its real-time event stream, the node protocol used by
worker nodes, and the payload KyberForge pushes to external dashboards. The examples are
responses captured from a running server; long paths are shortened.

- [Overview](#overview)
- [Authentication](#authentication)
- [Errors](#errors)
- [Real-time events (SSE)](#real-time-events-sse)
- [Jobs & queue](#jobs--queue-apiv1jobs)
- [Nodes & onboarding](#nodes--onboarding-apiv1nodes)
- [Node protocol (worker nodes)](#node-protocol-worker-nodes)
- [External dashboard push](#external-dashboard-push-apiv1integrationsdashboard)
- [Other endpoints](#other-endpoints)

---

## Overview

| | |
| --- | --- |
| **Base URL** | `http://<host>:8888/api/v1`, for example `http://localhost:8888/api/v1` |
| **Content type** | Requests and responses are `application/json; charset=utf-8`. The exceptions are file transfer endpoints (`application/octet-stream`, `application/zip`) and the event stream (`text/event-stream`). |
| **Timestamps** | Fields ending in `_ts` are Unix seconds. The dashboard push payload uses RFC 3339 strings (`2026-12-03T05:15:28Z`). |
| **Progress** | `progress` is a fraction from `0` to `1` for the current stage. `eta_seconds` is `-1` when unknown. |
| **IDs** | Job IDs are integers. Node IDs are strings (`local` is the built-in node; paired nodes look like `n_857071d4d272`). |
| **Health** | `GET /healthz` returns `{"status":"ok"}` (outside `/api/v1`). |

A few endpoints are also served without the version prefix (`/api/repos…`,
`/api/plugins/install`). Prefer `/api/v1`.

## Authentication

There are three kinds of caller:

| Caller | Endpoints | Authentication |
| --- | --- | --- |
| **Web UI / admin scripts** | everything under `/api/v1` except `/api/v1/node/*` | **None.** Run KyberForge on a trusted network, or put it behind a reverse proxy that handles authentication (forward-auth, basic auth, mTLS). |
| **Worker nodes** | `/api/v1/node/*` | `Authorization: Bearer <node_key>`. The node gets this key when it redeems a one-time pairing token. |
| **External dashboards** *(outbound)* | KyberForge → `POST <dashboard>/api/kyberforge/ingest` | KyberForge sends `Authorization: Bearer <api_key>` with the key configured in Settings → About. The dashboard compares it with its own secret (`KYBERFORGE_TOKEN` in rip-dashboard). |

Pairing tokens (`kfp_…`) are single-use and expire after one hour. Node keys (`kfn_…`) are stored
only as SHA-256 hashes. Re-pairing a node rotates its key, and unlinking it revokes the key.

```bash
# a node-authenticated call
curl -s -X POST http://localhost:8888/api/v1/node/heartbeat \
  -H "Authorization: Bearer kfn_a49ef7aea9ed…" \
  -d '{"active_workers":0,"version":"0.5.0"}'
```

## Errors

Every non-2xx JSON response has the same shape:

```json
{
  "code": "not_found",
  "message": "not found",
  "error": "not found",
  "status": 404
}
```

| Field | Meaning |
| --- | --- |
| `code` | Stable, machine-readable code. Branch on this. |
| `message` | Human-readable reason, suitable for showing to a user. |
| `error` | The same text as `message`, kept for clients written against the original `{"error": "…"}` shape. |
| `status` | The HTTP status code. |

Default codes by status: `bad_request` (400), `unauthorized` (401), `forbidden` (403),
`not_found` (404), `conflict` (409), `payload_too_large` (413), `unprocessable` (422),
`internal` (500).

Specific codes:

| Code | Status | When |
| --- | --- | --- |
| `lease_lost` | 409 | A node reports on a job it no longer holds (lease expired, job cancelled or finished, node re-paired). |
| `node_key_missing` / `node_key_unknown` | 401 | The node request has no bearer key, or an unknown one (the node was unlinked or re-paired). |
| `pairing_token_invalid` / `pairing_token_used` / `pairing_token_expired` | 401 | Redeeming a pairing token failed. |
| `invalid_base_url` | 400 | The dashboard push base URL is not an absolute http(s) URL. |
| `module_not_verified` | 422 | A custom Go module could not be found on proxy.golang.org. The response includes `"can_force": true`. |

Examples:

```bash
curl -s http://localhost:8888/api/v1/jobs/abc
# {"code":"bad_request","message":"invalid job id","error":"invalid job id","status":400}

curl -s -X POST http://localhost:8888/api/v1/jobs/999999/retry
# {"code":"bad_request","message":"job 999999 is not failed or cancelled","error":"…","status":400}

curl -s -X POST http://localhost:8888/api/v1/node/heartbeat -H "Authorization: Bearer kfn_wrong" -d '{}'
# {"code":"node_key_unknown","message":"unknown node key: this node was unlinked or re-paired; generate a new pairing token in Settings → Nodes", …,"status":401}
```

Job failures are never reduced to a generic message. A failed job keeps its explicit reason in
`error` and the captured process stderr in `log_tail`; see the job detail endpoint below.

---

## Real-time events (SSE)

`GET /api/v1/events` is a [Server-Sent Events](https://developer.mozilla.org/docs/Web/API/Server-sent_events)
stream. Each `snapshot` event carries the full dashboard state. It is sent on every change
(throttled to about 3 per second) and at least every 5 seconds.

```bash
curl -N http://localhost:8888/api/v1/events
```

```
retry: 3000

event: snapshot
data: {"stats":{"active_workers":1,"worker_slots":3,"online_nodes":2,"nodes":2,"queued":0,"running":2,"completed":4,"failed":0,"cancelled":1},"active":[…],"queued":[…],"recent":[…],"nodes":[…],"scanning":false,"last_scan":{…},"server_time":1796274930,"warnings":[],"problems":[],"file_counts":{"done":4}}
```

`GET /api/v1/status` returns the same snapshot once.

| Snapshot field | Contents |
| --- | --- |
| `stats` | `active_workers`, `worker_slots`, `online_nodes`, `nodes`, `queued`, `running`, `completed`, `failed`, `cancelled` |
| `active`, `queued`, `recent` | job lists: running jobs; queued jobs (up to 200); the last 50 finished jobs |
| `nodes` | every node (same shape as `GET /nodes`) |
| `warnings` | conditions that would otherwise stall work silently, e.g. no workers enabled, a shared-mode node whose mounts fail, a failing dashboard push |
| `problems` | library files FFprobe could not read, with the reason |

```js
const es = new EventSource("/api/v1/events");
es.addEventListener("snapshot", (e) => render(JSON.parse(e.data)));
```

---

## Jobs & queue (`/api/v1/jobs`)

### Job object

```json
{
  "id": 5,
  "file_id": 5,
  "source_path": "/media/files/Another_Movie_20261124_120000.mkv",
  "rel_path": "Another_Movie_20261124_120000.mkv",
  "plugin_id": "ffmpeg",
  "status": "running",
  "stage": "encoding",
  "progress": 0.034,
  "eta_seconds": 65,
  "high_res": false,
  "width": 1280,
  "height": 720,
  "duration": 240,
  "size": 223839546,
  "node_id": "local",
  "node_name": "forge-main",
  "worker_id": "w1",
  "lease_expires_ts": 1796274988,
  "attempts": 1,
  "max_attempts": 3,
  "cancel_requested": false,
  "error": "",
  "output_path": "",
  "output_size": 0,
  "outputs": [],
  "note": "",
  "created_ts": 1796274922,
  "started_ts": 1796274925,
  "finished_ts": 0,
  "updated_ts": 1796274928
}
```

| Field | Notes |
| --- | --- |
| `status` | `queued` · `running` · `completed` · `failed` · `cancelled` |
| `stage` | Current step: `queued`, `starting`, `downloading` (network nodes), `reading` (shared nodes), `probing`, `encoding`, `verifying`, `uploading`, `moving`, `done`, `failed`, `cancelled`. Plugins can report their own stages, e.g. `remuxing`. |
| `progress`, `eta_seconds` | Progress of the current stage (0–1) and the estimated seconds to completion (`-1` when unknown). |
| `node_id`, `node_name`, `worker_id` | The node and worker currently holding the job, or the last one that held it. |
| `error` | Explicit failure reason, e.g. `ffmpeg exited with code 8: Error splitting the argument list: Option not found`. On a re-queued job it holds the previous attempt's reason. |
| `log_tail` | Up to 32 KB of captured stderr. Only included by `GET /jobs/{id}`. |
| `output_path`, `output_size` | The main (primary) output. Kept for compatibility. |
| `outputs` | Every file delivered by the job, primary first: `[{"role":"primary","path","size","width","height","codec"}, {"role":"secondary","path":"/media/movies/Movie.compat.mp4","size":851968,"width":1280,"height":720,"codec":"h264","downscaled":true,"note":"h264 1280x720 (libx264) in 41s, downscaled"}]`. `downscaled` is only `true` for a copy scaled down to a target size. Empty until the job completes, and for skipped jobs. |
| `note` | Completion summary, e.g. `h264 → hevc 1280x720 (libx265) in 1s, 2.89x · 2.3 MiB → 493.1 KiB (-79%)`. |
| `high_res` | The file meets the 1080p threshold, so the high-res node restriction applies to it. |

### List jobs

`GET /api/v1/jobs?status=<csv>&limit=<n>&order=recent`

| Query | Default | |
| --- | --- | --- |
| `status` | all | comma-separated statuses, e.g. `queued,running` |
| `limit` | 100 | |
| `order` | queue order | `recent` sorts finished jobs newest first |

Running jobs are always listed first. `log_tail` is omitted from lists.

```bash
curl -s "http://localhost:8888/api/v1/jobs?status=running,queued"
curl -s "http://localhost:8888/api/v1/jobs?status=failed,completed&order=recent&limit=20"
```

```json
[
  { "id": 5, "status": "running", "stage": "encoding", "progress": 0.034, "eta_seconds": 65, "node_name": "forge-main", "rel_path": "Another_Movie_20261124_120000.mkv", "…": "…" },
  { "id": 7, "status": "queued",  "stage": "queued",   "progress": 0,     "eta_seconds": -1, "node_name": "",           "rel_path": "Queued_Show_S01E01_20261124_130000.mkv", "…": "…" }
]
```

### Job detail, failure log and event log

`GET /api/v1/jobs/{id}` returns the job with `log_tail`, plus its event log (the newest 500
entries, oldest first).

```bash
curl -s http://localhost:8888/api/v1/jobs/3
```

```json
{
  "job": {
    "id": 3,
    "status": "failed",
    "stage": "failed",
    "node_name": "forge-main",
    "error": "ffmpeg exited with code 8: Error splitting the argument list: Option not found",
    "log_tail": "Unrecognized option 'bogus_option'.\nError splitting the argument list: Option not found\n",
    "…": "…"
  },
  "events": [
    { "id": 21, "job_id": 3, "ts": 1796274801, "level": "info",  "node_id": "",      "message": "queued for ffmpeg (h264 640x360)" },
    { "id": 40, "job_id": 3, "ts": 1796274890, "level": "info",  "node_id": "local", "message": "claimed by forge-main/w1 (attempt 1/1)" },
    { "id": 41, "job_id": 3, "ts": 1796274890, "level": "info",  "node_id": "local", "message": "ffmpeg -hide_banner -nostdin -y … -bogus_option 1 …/Waiting_One.mkv" },
    { "id": 42, "job_id": 3, "ts": 1796274890, "level": "error", "node_id": "local", "message": "failed: ffmpeg exited with code 8: Error splitting the argument list: Option not found" }
  ]
}
```

Event `level` is `info`, `warn` or `error`. Lease expiries, re-queues, mount problems, plugin warnings
and output moves are all recorded here.

### Cancel

`POST /api/v1/jobs/{id}/cancel`

- A queued job is cancelled immediately.
- A running job is flagged with `cancel_requested: true`. Its worker kills the process at its next
  progress report (within about a second) and the job ends as `cancelled`.

The response is the updated job.

```bash
curl -s -X POST http://localhost:8888/api/v1/jobs/7/cancel
```

```json
{ "id": 7, "status": "cancelled", "stage": "cancelled", "error": "cancelled by user before start", "…": "…" }
```

### Retry

`POST /api/v1/jobs/{id}/retry` re-queues a `failed` or `cancelled` job with a fresh attempt
budget. It responds `{"ok": true}`, or `400 bad_request` if the job is not failed or cancelled.

```bash
curl -s -X POST http://localhost:8888/api/v1/jobs/3/retry
# {"ok":true}
```

### Remove and clear history

```bash
# remove one finished job
curl -s -X DELETE http://localhost:8888/api/v1/jobs/3
# {"deleted":1}

# clear finished jobs; "statuses" may contain completed, failed, cancelled (default: all three)
curl -s -X POST http://localhost:8888/api/v1/jobs/clear -d '{"statuses":["completed"]}'
# {"deleted":4}
```

### Scan the library

`POST /api/v1/library/scan` starts a scan and returns `202 {"triggered": true}`. The result appears
as `last_scan` in the status snapshot.

---

## Nodes & onboarding (`/api/v1/nodes`)

### Node object

```json
{
  "id": "n_857071d4d272",
  "name": "gpu-box",
  "is_local": false,
  "hardware": {
    "hostname": "gpu-box", "os": "linux", "arch": "amd64", "cpus": 16, "memory_bytes": 33554432000,
    "ffmpeg_version": "6.1.1-3ubuntu5",
    "render_devices": ["/dev/dri/renderD128"], "nvidia_gpus": [],
    "hw_encoders": ["hevc_qsv", "hevc_vaapi"],
    "binaries": ["ffmpeg", "ffprobe", "lz4"],
    "plugins": ["ffmpeg"],
    "plugin_versions": {"ffmpeg": "1.0.0"},
    "mounts": {
      "source_dir": "/media/files", "dest_dir": "/media/movies",
      "source_ok": true, "dest_ok": true, "dest_writable": true, "checked_ts": 1796274928
    }
  },
  "version": "0.5.0",
  "address": "192.168.1.20",
  "workers_enabled": true,
  "worker_count": 2,
  "transfer_mode": "shared",
  "active_workers": 1,
  "created_ts": 1796274928,
  "paired_ts": 1796274928,
  "last_seen_ts": 1796274930,
  "online": true,
  "delivery_failures": 0
}
```

| Field | Notes |
| --- | --- |
| `online` | `true` if the last heartbeat arrived within 30 seconds. |
| `workers_enabled`, `worker_count` | The node's worker pool, configurable per node. |
| `transfer_mode` | `network` (default) or `shared`. See [transfer modes](#configure-workers-and-transfer-mode). |
| `hardware.mounts` | Shared mode only: the node's own check of the library paths. When it fails, `error` explains why and the node claims no jobs. |
| `hardware.plugin_errors` | Per-plugin reasons why a script package could not be synced to the node. |
| `delivery_failures` | Consecutive shared-mode deliveries whose output the main server couldn't see. Any successful delivery resets it. |
| `paused_reason`, `paused_ts` | Set when KyberForge turned the node's workers off by itself, by default after 2 consecutive `output_not_visible` failures. `PATCH /nodes/{id}` with `{"workers_enabled":true}` resumes the node and clears both, as does switching it to `transfer_mode: "network"`. |

```bash
curl -s http://localhost:8888/api/v1/nodes
```

### Onboarding flow (Komodo-style)

```
Admin / UI                         KyberForge                           New node
    │ POST /pairing {name,mode} ──▶ │                                       │
    │ ◀── token (shown once) ────── │                                       │
    │ (run the snippet on the node with KF_PAIR_TOKEN=…)                    │
    │                               │ ◀── POST /node/pair {token,hardware} ─│
    │                               │ ─── node_id + node_key ─────────────▶ │  (saved to /config/node.json)
    │ GET /pairing/{id} (poll) ───▶ │ status: handshake                     │
    │                               │ ◀── POST /node/heartbeat (Bearer) ────│
    │ GET /pairing/{id} ──────────▶ │ status: verified, node online         │
```

#### 1. Create a pairing token

`POST /api/v1/pairing`

| Body field | |
| --- | --- |
| `name` | optional node name |
| `transfer_mode` | optional: `network` (default) or `shared` |

The secret `token` appears **only** in this response.

```bash
curl -s -X POST http://localhost:8888/api/v1/pairing -d '{"name":"gpu-box","transfer_mode":"shared"}'
```

```json
{
  "id": "7fc3b4c42115",
  "name_hint": "gpu-box",
  "repair_node": "",
  "transfer_mode": "shared",
  "status": "pending",
  "node_id": "",
  "message": "",
  "created_ts": 1796274928,
  "expires_ts": 1796278528,
  "handshake_ts": 0,
  "verified_ts": 0,
  "token": "kfp_e86fe4ded7e6164696b2f92a0978326b4828386efbd0d064",
  "server_url": "http://kyberforge:8888",
  "image": "ghcr.io/novapixel1010/kyberforge:latest"
}
```

To re-pair an existing node (which rotates its key), use `POST /api/v1/nodes/{id}/repair`. It
returns the same shape, bound to that node.

#### 2. Start the node with the token

```bash
docker run -d --name gpu-box \
  -e KF_MODE=node -e KF_SERVER_URL=http://kyberforge:8888 \
  -e KF_PAIR_TOKEN=kfp_e86fe4ded7e6… -e KF_NODE_NAME=gpu-box \
  -v ./gpu-box/config:/config -v /tmp/gpu-box:/tmp/unmanic \
  ghcr.io/novapixel1010/kyberforge:latest
```

The node redeems the token itself; see [`POST /node/pair`](#redeem-a-pairing-token).

#### 3. Watch the handshake

`GET /api/v1/pairing/{id}`

The pairing `status` moves through these values:
- `pending`: not redeemed yet
- `handshake`: the node redeemed the token
- `verified`: the first heartbeat arrived
- `expired`: the token expired unused

Once a node has paired, the response also includes `node`.

```bash
curl -s http://localhost:8888/api/v1/pairing/7fc3b4c42115
```

```json
{
  "pairing": { "id": "7fc3b4c42115", "status": "verified", "node_id": "n_857071d4d272", "message": "first heartbeat received", "verified_ts": 1796274928, "…": "…" },
  "node":    { "id": "n_857071d4d272", "name": "gpu-box", "online": true, "transfer_mode": "shared", "…": "…" }
}
```

### Configure workers and transfer mode

`PATCH /api/v1/nodes/{id}`. Every field is optional:

| Field | Type | |
| --- | --- | --- |
| `workers_enabled` | bool | Turn the node's workers on or off. Running jobs finish first. |
| `worker_count` | int (0–64) | Number of parallel workers on the node. |
| `name` | string | Display name. |
| `transfer_mode` | `"network"` \| `"shared"` | How the node gets files. Not allowed on the built-in node. |

```bash
curl -s -X PATCH http://localhost:8888/api/v1/nodes/n_857071d4d272 -d '{"worker_count":2,"transfer_mode":"network"}'
```

The response is the updated node object.

**Transfer modes**

- **`network`** (default): the node downloads the source over HTTP, processes it in its local
  cache and uploads the result. This adds copy time and suits remote or off-site nodes.
- **`shared`**: the node reads and writes the library directly through its own mounts.
  - The *container* paths (the right side of `host:container` volume mappings) must be identical
    on the main server and the node, for example both mapping their storage to `/media/files` and
    `/media/movies`.
  - The main server writes a `.kyberforge-library-id` marker into both directories. The node must
    see the same marker at the same paths.
  - A node that fails this check claims no jobs, and `hardware.mounts.error` and the dashboard
    warnings explain why.

```bash
curl -s -X PATCH http://localhost:8888/api/v1/nodes/n_857071d4d272 -d '{"transfer_mode":"ftp"}'
# {"code":"bad_request","message":"transfer_mode must be \"network\" or \"shared\"", …,"status":400}
```

### Unlink

`DELETE /api/v1/nodes/{id}` revokes the node's key and re-queues its running jobs. The built-in node
cannot be unlinked.

---

## Node protocol (worker nodes)

Every endpoint below except `/node/pair` requires `Authorization: Bearer <node_key>`. Nodes call them
automatically; they are documented here for alternative worker implementations.

### Redeem a pairing token

`POST /api/v1/node/pair` (no authentication)

```bash
curl -s -X POST http://localhost:8888/api/v1/node/pair -d '{
  "token": "kfp_e86fe4ded7e6…", "name": "gpu-box", "version": "0.5.0",
  "hardware": {"hostname": "gpu-box", "cpus": 16, "binaries": ["ffmpeg","ffprobe"], "plugins": ["ffmpeg"]}
}'
```

```json
{ "node_id": "n_857071d4d272", "node_name": "gpu-box", "node_key": "kfn_a49ef7aea9ed4025f87d52610429805ceb6e5073b35b45b62275e1353eb779d4" }
```

Redeeming the same token again returns
`401 {"code":"pairing_token_used","message":"pairing token is handshake; generate a new one", …}`.

### Heartbeat

`POST /api/v1/node/heartbeat`, sent every 5 seconds.

| Body field | |
| --- | --- |
| `active_workers` | number of busy workers |
| `version` | node version |
| `started` | `true` on the first heartbeat after the process starts; KyberForge then immediately re-queues any jobs the node held before it restarted |
| `hardware` | optional; sent at most once a minute, or whenever it changes |

The response is the node's desired configuration:

```json
{
  "node_id": "n_857071d4d272",
  "node_name": "gpu-box",
  "workers_enabled": true,
  "worker_count": 1,
  "plugins": [ { "id": "remux-mp4", "version": "1.3.0", "sha256": "84b77555…" } ],
  "transfer_mode": "shared",
  "source_dir": "/media/files",
  "dest_dir": "/media/movies",
  "source_marker": "kflib-e75d41f545dc98bd68ff539e",
  "dest_marker": "kflib-e75d41f545dc98bd68ff539e"
}
```

`plugins` lists the repository script packages the node must have installed. Nodes fetch any that
are missing or outdated from `GET /node/plugins/{id}/archive` and check the archive against
`sha256`.

### Claim, progress, result

| Endpoint | Purpose |
| --- | --- |
| `POST /node/claim` `{"worker_id":"w1"}` | Leases the next eligible job for 60 s, or returns `{}` if there is none. A job is eligible when its plugin is enabled and present on this node, its high-res restriction allows this node, and (in shared mode) the node's mount check passed. |
| `POST /node/jobs/{id}/progress` `{"stage","progress","logs":[{"level","message"}]}` | Reports progress and extends the lease. The response is `{"cancel": bool}`. A `409 lease_lost` means the node must abandon the job. |
| `GET /node/jobs/{id}/source` | Network mode: download the input (supports `Range`). |
| `PUT /node/jobs/{id}/artifact?role=&name=&note=&codec=&width=&height=&downscaled=` | Network mode: upload an additional output (e.g. `role=secondary`) as the raw body *before* the result. KyberForge stages it for this node and attempt only. |
| `PUT /node/jobs/{id}/result?name=&note=&skipped=&width=&height=&codec=` | Network mode: upload the primary output as the raw body. KyberForge moves the staged artifacts and then the primary into the library. Delivery is all-or-nothing: if any move fails, files already moved are removed and the job fails. |
| `POST /node/jobs/{id}/placed` `{"path","note","skipped","width","height","codec","size","extra":[{"role","path","note","width","height","codec","downscaled","size"}]}` | Shared mode: the node already wrote the outputs. KyberForge checks that each path belongs to this job, and that it can see each file there with the reported `size`. A missing or short file is re-checked for up to `KF_DELIVERY_VISIBILITY_WAIT` (3 s). It then returns `422`: code `output_not_visible` for a file it still can't see (counted towards the automatic pause), and code `unprocessable` for a wrong path. The node then removes the files it wrote. |
| `POST /node/jobs/{id}/fail` `{"reason","log_tail","cancelled"}` | Reports a failure or cancellation with its explicit reason and stderr. Staged artifacts are discarded. |

The claim response (an assignment):

```json
{
  "job_id": 6,
  "source_path": "/media/files/Long_Movie_20261120_101010.mkv",
  "rel_path": "Long_Movie_20261120_101010.mkv",
  "plugin_id": "ffmpeg",
  "config": { "target_codec": "hevc", "hw_accel": "none", "preset": "veryfast", "quality": 30, "container": "mkv", "…": "…" },
  "probe": { "format": "matroska,webm", "duration": 240, "width": 1280, "height": 720, "codec": "h264", "streams": [ … ] },
  "size": 223839546,
  "transfer_mode": "shared",
  "dest_dir": "/media/movies",
  "attempt": 1,
  "max_attempts": 3
}
```

If a node stops heart-beating, its leases expire after 60 s. The job is then re-queued
(`lease expired: node "gpu-box" stopped reporting progress (attempt 1/3, requeued)`), or failed
once its `max_attempts` are used up.

---

## External dashboard push (`/api/v1/integrations/dashboard`)

KyberForge can **push** its queue to an external dashboard such as
[rip-dashboard](../dashbroad/), so the dashboard never has to poll.

- **Off by default.** Configure it in Settings → About → External Dashboard Push, or with these
  endpoints.
- **What it sends:** a full snapshot, with `waiting_to_encode`, `encoding` (progress, ETC, node),
  and the recent `completed` and `failed` jobs.
- **When it sends:** within about 3 seconds of any change, plus on a heartbeat (30 s by default).
  A failing push shows its reason in Settings → About and as a dashboard warning.

### Get settings

`GET /api/v1/integrations/dashboard`. The API key is never returned; you only see whether one is
set and its last four characters.

```json
{
  "enabled": true,
  "base_url": "https://movierip.example.com/",
  "interval_seconds": 30,
  "has_api_key": true,
  "api_key_hint": "…oken",
  "endpoint": "https://movierip.example.com/api/kyberforge/ingest",
  "schema": "kyberforge.dashboard.v1",
  "last": { "ok": true, "reason": "change", "url": "https://movierip.example.com/api/kyberforge/ingest", "status_code": 200, "status": "200 OK", "body": "{\"ok\":true,…}", "duration_ms": 4, "at": "2026-12-03T05:15:29Z", "items": 3 }
}
```

### Save settings

`PUT /api/v1/integrations/dashboard`

| Field | |
| --- | --- |
| `enabled` | `false` by default |
| `base_url` | The dashboard root, e.g. `http://rip:8085` or `https://movierip.example.com/`. KyberForge appends `/api/kyberforge/ingest`. A full ingest URL is also accepted. |
| `api_key` | **Omit it to keep the stored key**; `""` removes it. Sent as `Authorization: Bearer <api_key>`. |
| `interval_seconds` | Heartbeat interval, at least 5, default 30. |

```bash
curl -s -X PUT http://localhost:8888/api/v1/integrations/dashboard \
  -d '{"enabled":true,"base_url":"http://rip:8085","api_key":"s3cret-token","interval_seconds":30}'
```

### Test push

`POST /api/v1/integrations/dashboard/test` sends one real snapshot (`"reason": "test"`) using the
settings in the body (merged with the saved key) **without saving them**. It always returns `200`;
check `ok`.

```bash
curl -s -X POST http://localhost:8888/api/v1/integrations/dashboard/test \
  -d '{"base_url":"http://rip:8085","api_key":"s3cret-token"}'
```

```json
{ "ok": true, "reason": "test", "url": "http://rip:8085/api/kyberforge/ingest", "status_code": 200, "status": "200 OK",
  "body": "{\"ok\":true,\"received\":{\"completed\":4,\"encoding\":2,\"failed\":0,\"waiting\":0},\"schema\":\"kyberforge.dashboard.v1\"}",
  "duration_ms": 3, "at": "2026-12-03T05:15:29Z", "items": 6 }
```

Failures report exactly what happened:

| Situation | `error` |
| --- | --- |
| Nothing listening | `connection failed: dial tcp 127.0.0.1:18099: connect: connection refused` |
| Wrong token | `dashboard returned HTTP 401 Unauthorized: missing or wrong bearer token (must equal KYBERFORGE_TOKEN on the dashboard)` |
| Ingest disabled on the dashboard | `dashboard returned HTTP 403 Forbidden: KyberForge ingest is off on this dashboard: set KYBERFORGE_TOKEN (and the same token in KyberForge)` |
| Not a dashboard / wrong URL | `dashboard returned HTTP 404 Not Found: … — is this a rip-dashboard with KyberForge ingest (/api/kyberforge/ingest)?` |

### Outbound webhook schema: `kyberforge.dashboard.v1`

```
POST <base_url>/api/kyberforge/ingest
Content-Type: application/json
Authorization: Bearer <api_key>              (only if configured)
User-Agent: KyberForge/<version>
X-KyberForge-Schema: kyberforge.dashboard.v1
```

```json
{
  "schema": "kyberforge.dashboard.v1",
  "source": { "name": "kyberforge", "instance": "forge-main", "version": "0.5.0", "url": "http://kyberforge:8888" },
  "sent_at": "2026-12-03T05:15:29.278Z",
  "reason": "change",
  "stats": { "waiting": 1, "encoding": 2, "completed": 4, "failed": 1, "nodes_online": 2, "active_workers": 2 },

  "waiting_to_encode": [
    {
      "job_id": 7,
      "key": "Queued_Show_S01E01_20261124_130000",
      "title": "Queued Show S01E01",
      "file": "Queued_Show_S01E01_20261124_130000.mkv",
      "path": "/media/files/Queued_Show_S01E01_20261124_130000.mkv",
      "rel_path": "Queued_Show_S01E01_20261124_130000.mkv",
      "size": 635447,
      "plugin": "ffmpeg",
      "width": 640, "height": 360, "high_res": false,
      "added_at": "2026-12-03T05:15:22Z",
      "position": 1,
      "attempts": 0
    }
  ],

  "encoding": [
    {
      "job_id": 5,
      "key": "Another_Movie_20261124_120000",
      "title": "Another Movie",
      "file": "Another_Movie_20261124_120000.mkv",
      "path": "/media/files/Another_Movie_20261124_120000.mkv",
      "rel_path": "Another_Movie_20261124_120000.mkv",
      "size": 223839546,
      "plugin": "ffmpeg",
      "stage": "encoding",
      "percent": 37.5,
      "eta_seconds": 65,
      "finish_at": "2026-12-03T05:16:33Z",
      "node": "forge-main",
      "node_id": "local",
      "worker": "w1",
      "attempt": 1,
      "duration_s": 240,
      "started_at": "2026-12-03T05:15:25Z",
      "updated_at": "2026-12-03T05:15:28Z"
    }
  ],

  "completed": [
    {
      "job_id": 1,
      "key": "7000077244_1_20261119_021405",
      "title": "7000077244 1",
      "file": "7000077244_1_20261119_021405.mkv",
      "path": "/media/files/7000077244_1_20261119_021405.mkv",
      "output_path": "/media/movies/7000077244_1_20261119_021405.mkv",
      "output_size": 504934,
      "outputs": [
        { "role": "primary", "path": "/media/movies/7000077244_1_20261119_021405.mkv", "size": 504934, "width": 1280, "height": 720, "codec": "hevc" }
      ],
      "size": 2411520,
      "status": "completed",
      "node": "forge-main",
      "note": "h264 → hevc 1280x720 (libx265) in 1s, 2.89x · 2.3 MiB → 493.1 KiB (-79%)",
      "started_at": "2026-12-03T05:12:40Z",
      "finished_at": "2026-12-03T05:12:41Z",
      "took_s": 1
    }
  ],

  "failed": [
    {
      "job_id": 3,
      "key": "Waiting_One_20261121_090000",
      "title": "Waiting One",
      "file": "Waiting_One_20261121_090000.mkv",
      "path": "/media/files/Waiting_One_20261121_090000.mkv",
      "size": 635447,
      "status": "failed",
      "node": "forge-main",
      "error": "ffmpeg exited with code 8: Error splitting the argument list: Option not found",
      "finished_at": "2026-12-03T05:14:50Z"
    }
  ],

  "nodes": [
    { "id": "local", "name": "forge-main", "online": true, "active_workers": 1, "worker_slots": 1, "transfer_mode": "local" },
    { "id": "n_857071d4d272", "name": "gpu-box", "online": true, "active_workers": 1, "worker_slots": 2, "transfer_mode": "shared" }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `reason` | `change` (the queue changed), `heartbeat` (keep-alive) or `test` (Test Push button). |
| Snapshot semantics | Every push is the **complete current state**. A receiver should replace its previous copy rather than append. `completed` and `failed` carry the 50 most recent finished jobs; deduplicate by `job_id` if you keep history. |
| `key` | The source file name without its extension. It matches rip-dashboard's `names.json` keys and `watch/` file names, so real names typed into the dashboard apply to KyberForge items, and files present in both places can be deduplicated. |
| `title` | Derived from the file name: the `_YYYYmmdd_HHMMSS` stamp is removed and `_` becomes a space, the same rule rip-dashboard uses. |
| `percent`, `stage` | Progress (0–100) of the current stage. `stage` is `downloading`, `encoding`, `verifying`, `uploading`, `moving`, and so on. |
| `eta_seconds`, `finish_at` | Estimated time to completion as of `updated_at`, and the wall-clock finish time. `eta_seconds` is `-1` and `finish_at` is absent when unknown. |
| `node`, `worker` | Which node and worker is processing the job. |

**Expected response:** any `2xx` means the push was accepted (rip-dashboard replies
`{"ok":true,"received":{…}}`). For any other status, KyberForge records the code and the
`message`/`error` field (or the body) and shows it in the UI.

**Staleness:** receivers should treat the data as stale when no push has arrived for several
heartbeats. rip-dashboard hides KyberForge items after 120 s by default (`KYBERFORGE_STALE`) and
shows a warning instead.

The dashboard side of this contract is implemented in [`../dashbroad/kyberforge.go`](../dashbroad/kyberforge.go).

---

## Other endpoints

| Method & path | Purpose |
| --- | --- |
| `GET /settings/library` · `PUT /settings/library` | Source and destination directories, scan interval, minimum file age, delete-source, retry budget, resolution filter (`min_height` / `min_width`) and the high-res node restriction. The response includes `warnings` (inaccessible or unwritable directories, etc.). |
| `GET /plugins` · `PATCH /plugins/{id}` `{enabled,priority,config}` · `POST /plugins/{id}/install` · `POST /plugins/{id}/uninstall` | Installed plugins, with schema-driven `fields`, resolved `config`, `supported_by` / `pending_nodes` / `node_errors` per node, and `update_version`. `PATCH` returns `400` when the config fails the schema or the plugin's own checks, e.g. `Secondary output: the file-name suffix can't be empty …`. |
| `GET /repos` · `POST /repos` `{url}` · `DELETE /repos/{id}` · `POST /repos/refresh` `{id?}` · `GET /repos/plugins` · `POST /plugins/install` `{repo_id,plugin_id}` | Script-package marketplace. Refresh results carry the exact HTTP status or JSON parse location of any failure. |
| `GET /build` · `POST /build/plan/select` `{path,selected,version,replace}` · `POST /build/plan/reset` · `GET /build/generate?core_version=` · `POST /build/modules` · `DELETE /build/modules?path=` · `POST /build/runs` · `GET /build/runs/{id}?since=N` · `POST /build/runs/{id}/cancel` | Compiled Go modules (xcaddy-style): the running build versus the plan, pending changes, `kfbuild` / Dockerfile / Compose snippets, and the optional in-app builder with a live log and exit status. |
| `GET /about` | Version, commit, build date, Go version, uptime, directories and library file counts. `project` holds the About panel's `title`, `paragraph` and `links` (`[{label, url}]`), compiled in from `internal/about/about.json`. |
