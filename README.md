# KyberForge

A self-hosted, distributed media and task worker: an Unmanic alternative written in Go.
KyberForge watches a library folder, probes files with FFprobe, queues work and spreads it
across any number of worker nodes. It ships as one binary with the web UI embedded.

- **Video transcoding with FFmpeg** to HEVC, H.264 or AV1, in software or with VAAPI (Intel/AMD),
  Intel Quick Sync or NVIDIA NVENC.
- **Distributed workers.** Remote nodes pair with a one-time token, stream the source file over
  HTTP, process it locally and upload the result. No shared storage is needed.
- **Plugins and a marketplace.** FFmpeg and `lz4` are built in. More plugins can be installed
  from repositories (`repo.json` indexes). The official repository is pre-seeded, you can add
  your own, and installed plugins sync to every worker node automatically.
- **Failures stay visible.** Every failure carries an explicit reason and captured stderr.
  Files that FFprobe can't read appear on the dashboard. Jobs held by a dead node return to the
  queue automatically when their lease expires.

## Quick start (Docker Compose)

```yaml
services:
  kyberforge:
    image: ghcr.io/novapixel1010/kyberforge:latest
    container_name: kyberforge
    hostname: kyberforge
    restart: unless-stopped
    ports:
      - "8888:8888"
    environment:
      - PUID=1001
      - PGID=1001
      - TZ=America/Denver
    volumes:
      - ./config:/config                 # SQLite DB, node keys, plugin configs
      - /tmp/unmanic:/tmp/unmanic        # transcode scratch cache
      - /path/to/library:/media/files    # source / watch folder
      - /path/to/finished:/media/movies  # finished output folder
    devices:
      - /dev/dri:/dev/dri                # Intel/AMD GPU (VAAPI / QSV)
```

Open `http://<host>:8888`. The defaults already point the library at `/media/files` →
`/media/movies`, so new files are picked up on the first scan.

For **NVIDIA**, install the NVIDIA Container Toolkit, then add the override:

```bash
docker compose -f docker-compose.yml -f docker-compose.nvidia.yml up -d
```

It sets `runtime: nvidia` and reserves `capabilities: [gpu]`. The image already sets
`NVIDIA_DRIVER_CAPABILITIES=compute,video,utility`.

At startup the entrypoint does the following before dropping root with `gosu`:

- remaps the `kyber` user to `PUID`/`PGID`
- applies `TZ`
- fixes ownership of `/config` and `/tmp/unmanic`
- adds the user to whatever group owns each `/dev/dri/*` or `/dev/nvidia*` device (render group
  IDs differ between distros)
- warns if the media folders aren't writable

### Building the image

```bash
make docker
```

`make docker` runs a multi-stage build: Vite frontend → static Go binary (UI embedded via
`//go:embed`) → `ubuntu:24.04` runtime. The runtime image includes:

- `ffmpeg`/`ffprobe` 6.1, built with `*_vaapi`, `*_qsv` and `*_nvenc` encoders
- `lz4`, `gosu`, `tini`
- Mesa VA drivers (AMD), the Intel iHD and i965 drivers, oneVPL runtime (`libvpl2`,
  `libmfx-gen1.2`) and `vainfo`

Pass `--build-arg FFMPEG_FLAVOR=jellyfin` to use `jellyfin-ffmpeg7` instead.

## Adding worker nodes

Go to **Settings → Nodes → Add node** and follow the guided flow:

1. Name the node and confirm the server URL the node can reach. Set `KF_PUBLIC_URL` on the
   coordinator to pre-fill it.
2. Copy the generated Docker Compose, `docker run` or binary snippet. It contains a
   single-use pairing token that expires after 1 hour.
3. The checklist updates live: *node connected → handshake & key exchange → first heartbeat
   verified → connection health*, along with the hardware the node detected.

The token is exchanged for a permanent node key, stored in the node's `/config/node.json`.
**Re-pair** issues a token bound to the existing node and rotates its key. **Unlink** revokes
the key and returns the node's running jobs to the queue.

A node container only needs `/config` and `/tmp/unmanic`. It doesn't mount the library.

```bash
docker run -d --name kf-node --restart unless-stopped \
  -e KF_MODE=node -e KF_SERVER_URL=http://192.168.1.10:8888 \
  -e KF_PAIR_TOKEN=kfp_… -e KF_NODE_NAME=gpu-box \
  -e PUID=1001 -e PGID=1001 -e TZ=America/Denver \
  -v ./kf-node:/config -v /tmp/kf-node:/tmp/unmanic \
  --device /dev/dri:/dev/dri \
  ghcr.io/novapixel1010/kyberforge:latest
```

## Web UI

- **Dashboard.** Summary stats (active workers out of slots, queued, completed, failed). Each
  active job shows the file, a progress bar with the current stage (downloading, encoding,
  verifying, uploading, moving), the estimated time to completion and the node handling it.
  Below that: the queue (with high-res tags), files FFprobe couldn't read, and recent history.
  Clicking any job opens a drawer with the failure reason, captured stderr and the job's event
  log.
- **Settings → Library.** Source and destination folders, scan interval, minimum file age,
  delete-source option and retry budget. The section **Limit library search by FFprobe data**
  only queues video at or above the threshold (`height ≥ 1080` *or* `width ≥ 1920`, both
  configurable). A node selector restricts which nodes may claim those high-res jobs; other
  nodes skip them.
- **Settings → Workers.** The one place to switch workers on or off and set the worker count
  for each node. Newly linked nodes appear automatically.
- **Settings → Plugins.** Installed plugins, each with an enable toggle, priority, settings form
  (generated from the plugin's schema), update button and per-node sync status.
  **Install Plugin from Repo** opens the marketplace:
  - a repository selector and a **Refresh Repositories** button that shows any HTTP or parse
    error as written
  - **Manage Repositories**: add a custom `repo.json` URL, see each repository's status and
    last-synced time, and remove repositories
  - live search and tag filters
  - plugin cards with **Install / Update / Installed** and an **Info** drawer showing the
    description, changelog, version history, supported platforms and GPUs, and the source
    links
- **Settings → Nodes.** The onboarding flow, plus cards for each linked node: online status,
  hardware (CPU, RAM, GPUs, FFmpeg hardware encoders), worker usage, and the re-pair and unlink
  actions.
- **Settings → About.** Version, commit, build date, Go version, uptime and paths.

## Architecture

```
cmd/kyberforge/      entrypoint: `serve` (coordinator + built-in node), `node`, `version`
cmd/kf-repo/         builds a plugin repository (repo.json + checksummed zips)
repo/                the official plugin repository
internal/version/    build metadata injected via -ldflags
store/               SQLite (pure-Go, no cgo) with embedded, versioned migrations
runner/              scheduler (leases, heartbeats, recovery), FFprobe scanner, worker agent
  plugin/            Executor interface, schema, registry
  plugins/           marketplace: repo.json fetch, verified install, exec runner, node sync
    ffmpeg/          built-in transcoder
    lz4/             example non-media plugin
  probe/ proc/       ffprobe wrapper, stderr capture
server/              REST + SSE for the UI, node protocol, middleware, embedded SPA
web/                 Vite frontend, compiled into web/dist and embedded with //go:embed
docker/              entrypoint (PUID/PGID/TZ/GPU groups → gosu)
```

**Job lifecycle.**

1. The scanner walks the watch folder, skipping unchanged and still-copying files.
2. It runs FFprobe, applies the resolution filter, and offers each file to enabled plugins in
   priority order. The first plugin that accepts it gets a `queued` job, tagged `high_res`
   from the thresholds.
3. A worker claims the job with an atomic `UPDATE … RETURNING`. The claim only matches plugins
   that are enabled and installed on that node, and only high-res jobs the node is allowed to
   take. Each claim is a 60-second lease.
4. Progress reports double as lease heartbeats.
5. On success the coordinator moves the output into the destination (falling back to
   copy-and-rename across filesystems) and records the size change.
6. If a worker stops reporting, the reaper puts the job back in the queue with the reason
   (`lease expired: node "gpu-box" stopped reporting progress (attempt 1/3, requeued)`). After
   `max_attempts` it fails the job.
7. A node that restarts releases the jobs it held as soon as it sends its first heartbeat.

**Repository plugins** are exec-based packages: a `plugin.json` manifest plus an entrypoint that
reports progress on stdout. Installs are checksum-verified and extracted with Zip Slip
protection. See [`repo/README.md`](repo/README.md) for the package format, protocol and the
`kf-repo` tool that builds a repository.

| Endpoint | Purpose |
| --- | --- |
| `GET /api/repos` | list repositories and their sync status |
| `POST /api/repos` `{url}` | add a repository; it is fetched immediately and the result includes any error |
| `DELETE /api/repos/{id}` | remove a custom repository |
| `POST /api/repos/refresh` `{id?}` | refresh one or all repositories; returns the error for each |
| `GET /api/repos/plugins` | the catalogue across repositories, with installed/update state |
| `POST /api/plugins/install` `{repo_id, plugin_id}` | install or update |

The same paths are also served under `/api/v1/`.

**Built-in plugins.** Implement the interface below, register it in `cmd/kyberforge/main.go`,
and list the binaries it needs in `Manifest().Requires`. The queue, node protocol and UI need
no changes. Nodes only claim jobs for plugins whose binaries they have.

```go
type Executor interface {
    Manifest() Manifest                                         // id, name, schema fields, required binaries
    Accepts(c Candidate, cfg Config) (bool, string)             // route scanned files (reason when not)
    Execute(ctx context.Context, t *Task, r Reporter) (*Result, error) // do the work, report stage/progress/logs
}
```

## Configuration

| Env | Default | Purpose |
| --- | --- | --- |
| `KF_MODE` | `serve` | `serve` (coordinator) or `node` (remote worker) |
| `KF_ADDR` | `:8888` | listen address |
| `KF_DATA_DIR` | `/config` | database (`kyberforge.db`) and node credentials (`node.json`) |
| `KF_CACHE_DIR` | `/tmp/unmanic` | per-job scratch directories and uploads |
| `KF_PUBLIC_URL` | (from the request) | coordinator URL shown in onboarding snippets |
| `KF_NODE_NAME` | hostname | node display name |
| `KF_SERVER_URL`, `KF_PAIR_TOKEN` | — | node mode: coordinator URL and one-time pairing token |
| `KF_LOG_LEVEL` / `KF_LOG_FORMAT` | `info` / `text` | `log/slog` level; `json` for structured output |
| `KF_DEFAULT_REPO` | official repo URL | default plugin repository (`/config/plugins` holds installed packages) |
| `KF_FFMPEG`, `KF_FFPROBE` | from `PATH` | override binary paths |
| `PUID`, `PGID`, `TZ` | `1000`, `1000`, `Etc/UTC` | container user and timezone |

## Development

```bash
make web      # npm ci && vite build → web/dist
make build    # bin/kyberforge with the UI embedded
make test     # go vet + go test
make run      # serve with ./config and /tmp/kyberforge
```

Run `cd web && npm run dev` to work on the UI with hot reload. It proxies `/api` to
`127.0.0.1:8888`.

## Security notes

The node API is authenticated: pairing tokens are single-use and expire, and node keys are
stored only as SHA-256 hashes. **The web UI and its API currently have no login.** Expose port
8888 only on a trusted LAN, or put it behind a reverse proxy that handles authentication.

## License

Apache-2.0. See [LICENSE](LICENSE).
