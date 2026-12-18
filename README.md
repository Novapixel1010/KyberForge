# KyberForge

A self-hosted, distributed media and task worker: an Unmanic alternative written in Go.
KyberForge watches a library folder, probes files with FFprobe, queues work and spreads it
across any number of worker nodes. It ships as one binary with the web UI embedded.

- **Video transcoding with FFmpeg** to HEVC, H.264 or AV1, in software or with VAAPI (Intel/AMD),
  Intel Quick Sync or NVIDIA NVENC.
- **Distributed workers.** Remote nodes pair with a one-time token, stream the source file over
  HTTP, process it locally and upload the result. No shared storage is needed.
- **Compiled plugin modules, built like xcaddy.** Plugins are Go modules compiled into the
  binary. FFmpeg is the standard module; `lz4` and third-party modules are added with
  `kfbuild` (or a Docker build arg). The Plugins tab manages the module selection and generates
  the build commands.
- **Optional push to an external dashboard** (off by default): KyberForge pushes its
  waiting/encoding/completed/failed jobs to rip-dashboard or any receiver of the
  [`kyberforge.dashboard.v1`](api/README.md#external-dashboard-push-apiv1integrationsdashboard)
  payload. The ready-made rip-dashboard ingest is in [`dashbroad/`](dashbroad/).
- **Script packages.** Bash/Python plugins from `repo.json` repositories install at runtime and
  sync to every worker node, with no rebuild.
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

**Build date and commit.** Images built with `docker build` or `docker compose build` stamp the
build time automatically, so **Settings → About** shows it instead of `unknown`. To set it
yourself, or to record the commit too, pass build args (`make docker` already does this):

```bash
docker build --build-arg BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ) --build-arg COMMIT=$(git rev-parse --short HEAD) -t kyberforge .
```

## Adding worker nodes

Go to **Settings → Nodes → Add node** and follow the guided flow:

1. Name the node and confirm the server URL the node can reach. Set `KF_PUBLIC_URL` on the
   coordinator to pre-fill it.
2. Copy the generated Docker Compose, `docker run`, binary or **Apple silicon** snippet. It
   contains a single-use pairing token that expires after 1 hour.
3. The checklist updates live: *node connected → handshake & key exchange → first heartbeat
   verified → connection health*, along with the hardware the node detected.

The token is exchanged for a permanent node key, stored in the node's `/config/node.json`.
**Re-pair** issues a token bound to the existing node and rotates its key. **Unlink** revokes
the key and returns the node's running jobs to the queue.

### Apple silicon (M1–M4 Macs)

The published image is built for x86_64 (amd64) Linux hosts. On an Apple silicon Mac it would
only run under emulation, and its `/dev/dri` GPU passthrough fails on macOS. Build a native
`linux/arm64` image instead from the [`docker-arm/`](docker-arm/) folder. The **Apple silicon**
tab in the add-node flow shows this warning and a ready-made snippet:

```bash
git clone https://github.com/novapixel1010/kyberforge.git
cd kyberforge/docker-arm
cp .env.example .env    # KF_SERVER_URL, KF_PAIR_TOKEN, KF_NODE_NAME from the add-node flow
docker compose build    # builds kyberforge:arm64 (build context: the repository root)
docker compose up -d
```

- Docker on macOS has no GPU access, so FFmpeg encodes on the CPU (libx264/libx265/SVT-AV1).
  Plugins set to VAAPI, QSV or NVENC fall back to software with a warning in the job log. Give
  Docker Desktop enough CPUs and memory under **Settings → Resources**.
- The image is local only (`pull_policy: never`). *No such image* means the build step hasn't
  run yet.
- Shared transfer mode: uncomment the media volumes in `docker-arm/docker-compose.yml` and keep
  the container paths identical to the main server's.

### File transfer mode (per node)

Choose this per node in **Settings → Nodes** (or on the **Workers** tab), or when adding a node:

| Mode | What happens | Best for |
| --- | --- | --- |
| **Transfer files over network** *(default)* | The node downloads the source over HTTP, processes it in its local `/tmp/unmanic` cache and uploads the result. This adds copy time. | Remote or off-site nodes without access to the media storage |
| **Use shared / mapped directories** | The node reads the queued file and writes the finished file directly through its own mounts. Nothing is downloaded or uploaded. | Nodes that can reach the same storage (NAS, SMB/NFS, WSL) |

> **Container mount paths must match.** In shared mode, the *container* side of each volume
> mapping (the right side of `host:container`) must be identical on the main server and the
> node, even when the host paths differ:
>
> ```yaml
> # main server                                  # WSL node
> - /media/files/.unmanic-queue:/media/files     - /library/.unmanic-queue:/media/files
> - /media/files/Emby/encode:/media/movies       - /library/Emby/encode:/media/movies
> ```

To catch mismatches early:

- The main server writes a `.kyberforge-library-id` marker into the source and destination
  folders.
- A node in shared mode checks every minute that it sees the same marker at the same container
  paths. It tests that the destination is writable on the first check, after a change or
  failure, and then every 10 minutes. The test rewrites one hidden file,
  `.kyberforge-node-write-test`, in place and never deletes it (see
  [`.smbdelete` files](#smbdelete-files-on-smb-shares-macos-nodes)). The main server keeps
  `.kyberforge-write-test` the same way. Both are safe to ignore.
- A node that fails the check (for example, an empty folder that exists only because the image
  created it) does not claim jobs. Its card and the dashboard show the exact reason.
- The main server also confirms it can see every file a node writes before it marks the job
  done.
- Switching a node back to network mode always works.

> **Sharing via SMB with macOS is currently unstable.** When a Mac is connected to the SMB share
> (as a node or just as a client), files a node has just written can stay invisible to the main
> server for a while, get locked, or leave hidden `.smbdelete…` files. Use **Network** transfer
> for macOS nodes, or for any node while a Mac is connected to the share.

#### Delivery checks and automatic pause

When a shared-mode node reports a finished file, the main server checks that it can see it
before completing the job:

- If the file is there with the size the node reported, the job completes immediately.
- If it is missing, or still shorter than reported, the server re-checks with a short backoff
  (250 ms, 500 ms, 1 s, …) for up to 3 seconds. This rides out SMB/NFS directory-cache lag right
  after another host wrote the file. The job log notes `became visible on the main server after …`.
- If the file still can't be seen, the delivery fails with `422` and code
  `output_not_visible`. The error explains the mapping rule and the macOS SMB note.
- After **2 consecutive** such failures, KyberForge **turns the node's workers off**. The
  reason appears on the node's card (Settings → Nodes) and in Settings → Workers, with
  **Resume workers** and **Switch to network transfer & resume** buttons. Turning the workers
  back on clears the pause. Any successful delivery resets the count.
- A wrong path reported by a node is a configuration error. It fails immediately and doesn't
  count towards the pause.

To tune this, set `KF_DELIVERY_VISIBILITY_WAIT` (e.g. `5s`; `0` = check once) and
`KF_DELIVERY_FAILURE_PAUSE` (e.g. `3`; `0` = never pause) on the main server.

#### `.smbdelete…` files on SMB shares (macOS nodes)

Hidden files like `.smbdeleteYAA0a9d4.4` in the destination folder come from the **macOS SMB
client**, not from KyberForge. When something on the Mac deletes or replaces a file on an SMB
share while a Mac process still has it open, macOS renames it to `.smbdelete…` instead of
deleting it, and removes it once the last handle closes. If that handle is never released
cleanly, the file stays.

With a Mac node in shared mode, the destination is usually an SMB share mounted in macOS and
bind-mounted into Docker Desktop, whose file sharing can hold files open after the container
closed them. Versions before this fix created and **deleted** a write-test file in the
destination every minute, which could leave one `.smbdelete…` file per check. The write test
now rewrites one persistent file in place and runs at most every 10 minutes, so KyberForge no
longer deletes files in the destination during normal operation.

A `.smbdelete…` file can still appear briefly when a job **replaces** an existing output that
another client (Plex/Jellyfin, Finder previews) has open; the job log then says
`replacing existing …`. That file disappears when the reader closes it.

To avoid the macOS SMB client and Docker Desktop file sharing entirely, mount the share inside
Docker with a CIFS volume (see the commented example in
[`docker-arm/docker-compose.yml`](docker-arm/docker-compose.yml)).

**Cleaning up existing `.smbdelete…` files safely.** They are files that were already deleted,
so removing them loses nothing, but only remove them once nothing has them open:

1. List them, on the Mac (adjust the path to your share):

   ```bash
   find /Volumes/Media/finished -name '.smbdelete*' -ls
   ```

2. Check that no process still has them open. On the Mac:

   ```bash
   sudo lsof 2>/dev/null | grep smbdelete
   ```

   On the SMB server (Samba, TrueNAS or Synology over SSH):

   ```bash
   sudo smbstatus -L | grep smbdelete
   ```

3. If either shows a handle, stop the Mac node first (`cd docker-arm && docker compose down`;
   quitting Docker Desktop releases its file-sharing handles), then run step 2 again.
4. With no open handles, delete them, from the Mac or on the server:

   ```bash
   find /Volumes/Media/finished -name '.smbdelete*' -print -delete
   ```

5. Verify the fix: start the node again, leave it running for a day, then repeat step 1. No
   new files should appear, except briefly after a job replaced a file someone was reading.

In network mode, a node container only needs `/config` and `/tmp/unmanic`; it doesn't mount the
library:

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
- **Settings → Plugins** follows the `caddyserver.com/download` and `xcaddy` workflow:
  - A banner explains that **adding, removing or changing a compiled module requires a
    build** (`kfbuild`, the Go binary, or an image rebuild) and a restart of the coordinator
    *and every worker node*. Selecting a module only edits the build plan.
  - A **pending build changes** bar compares the running binary (read from Go build info) with
    your selection. Changes are listed as `+`, `−` and `~` (version change), with **Discard**
    and **Generate Build** buttons.
  - **Installed in current build**: the compiled plugins, each with a live enable toggle,
    priority and settings form.
  - **Module catalogue**: one card per module, with a status badge (`Active in Build`,
    `Pending Build`, `Pending Removal`, `Not in Build`), a **Select** button and **Info**. The
    Info drawer shows the description, module path, `--with` value, running and next-build
    versions, options, requirements, which nodes have the module compiled in, and the build
    impact.
  - **Custom Repo / Module**: add any Go module path, with an optional version and a local
    `replace` directory for plugin development. Each path is checked against
    proxy.golang.org so typos fail loudly; private modules can be added unverified. You can
    also add `repo.json` manifests that list `modules`.
  - **Generate Build** opens copy-ready snippets: the `kfbuild` command with `--with` flags, a
    builder-pattern `Dockerfile`, a Compose snippet, and `docker build --build-arg
    KF_MODULES=…`. With `KF_BUILDER=local` and Go on the host, **Build now** runs kfbuild on the
    server and streams the live log and exit status. It writes a new binary to
    `/config/builds/`, which you install yourself and then restart.
  - **Script packages (no rebuild)**: the runtime-installed repository plugins described above.
  - **FFmpeg → Secondary output** (off by default). Optionally writes a second, more compatible
    copy next to the main file, e.g. `Movie.mkv` plus `Movie.compat.mp4`. See
    [Secondary output](#secondary-output-ffmpeg-plugin) below.
- **Settings → Nodes.** The onboarding flow, plus cards for each linked node: online status,
  hardware (CPU, RAM, GPUs, FFmpeg hardware encoders), worker usage, and the re-pair and unlink
  actions.
- **Settings → About.** Version, commit, build date, Go version, uptime and paths. A panel
  next to them shows a short paragraph and links. They come from
  [`internal/about/about.json`](internal/about/about.json), which is compiled into the binary:
  edit that file and rebuild to change them (they can't be changed at runtime). Only
  `http(s)://` and `mailto:` links are shown. Below that is the
  **External Dashboard Push** card: enable it, set the base URL and optional bearer token, and use
  **Test Push**, which shows the exact HTTP status or connection error. Disabled by default.

## Architecture

```
cmd/kyberforge/      entrypoint: `serve` (coordinator + built-in node), `node`, `version`
cmd/kfbuild/         xcaddy-style builder: custom binaries with --with plugin modules
cmd/kf-repo/         builds a plugin repository (repo.json + checksummed zips)
app/                 the KyberForge program (importable, so kfbuild can wrap it)
internal/builder/    build engine + command/Dockerfile/Compose generators
repo/                the official plugin repository
internal/version/    build metadata injected via -ldflags
store/               SQLite (pure-Go, no cgo) with embedded, versioned migrations
runner/              scheduler (leases, heartbeats, recovery), FFprobe scanner, worker agent
  plugin/            Executor interface, schema, registry, RegisterModule
  modules/           compiled-module catalogue, running-build detection, build plan & diff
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

**Compiled plugin modules (xcaddy-style).** A module is a Go package that registers itself from
`init()`:

```go
func init() { plugin.RegisterModule(&MyPlugin{}) }
```

It is only in a binary if that binary's `main` imports it. `cmd/kyberforge` imports the
standard set (`ffmpeg`). `kfbuild` generates a `main` package with any selection of modules:

```bash
go install github.com/novapixel1010/kyberforge/cmd/kfbuild@latest
kfbuild build v0.3.0 \
  --with github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg \
  --with github.com/novapixel1010/kyberforge/runner/plugin/lz4 \
  --with github.com/you/kf-plugin@v1.2.0 \
  --with github.com/you/kf-dev=../kf-dev \
  --output ./kyberforge
./kyberforge list-modules
```

`--with module[@version][=replace]` uses xcaddy's syntax; `--core-dir` builds from a local
KyberForge checkout. To build an image, use `docker build --build-arg KF_MODULES="<module>
<module>@v1.2.0" .` or the builder-pattern Dockerfile the UI generates. Binaries built from the
module proxy don't embed the UI, so they serve it from `KF_WEB_DIR`
(`/usr/share/kyberforge/web` in the official image).

A plugin module implements this interface:, register it in `cmd/kyberforge/main.go`,
and list the binaries it needs in `Manifest().Requires`. The queue, node protocol and UI need
no changes. Nodes only claim jobs for plugins whose binaries they have.

```go
type Executor interface {
    Manifest() Manifest                                         // id, name, schema fields, required binaries
    Accepts(c Candidate, cfg Config) (bool, string)             // route scanned files (reason when not)
    Execute(ctx context.Context, t *Task, r Reporter) (*Result, error) // do the work, report stage/progress/logs
}
```

## Audio

**FFmpeg plugin audio options.** *Audio* can be *Copy (passthrough)*, *AAC*, *AC3 (Dolby
Digital)* or *Opus*. The audio bitrate applies per track. AC3 carries at most 5.1, so tracks
with more channels (e.g. 7.1) are downmixed to 5.1 and other tracks keep their layout. Use
448k–640k for 5.1 AC3 (640k is the AC3 maximum).

**AAC uses `libfdk_aac`** (Fraunhofer FDK AAC) when the node's FFmpeg includes it. Otherwise it
falls back to FFmpeg's native `aac` encoder and logs a warning in the job log. `libfdk_aac` is
non-free and can't be redistributed, so distro FFmpeg packages and the official image don't
include it. To use it, build FFmpeg with `--enable-libfdk-aac --enable-nonfree` and point
`KF_FFMPEG` (and `KF_FFPROBE`) at that build on each node. This applies to the main output, the
secondary output and the audio module.

**FFmpeg Audio Converter module** (`runner/plugin/audio`, plugin ID `audio`). This module
converts music and other audio-only files. It is in the **Module catalogue**, so select it
there and rebuild, or add `--with github.com/novapixel1010/kyberforge/runner/plugin/audio`
to `kfbuild`. It only picks up files that have audio and no video stream (embedded cover art
doesn't count as video), so video files are left to the FFmpeg plugin.

| Option | Default | Notes |
| --- | --- | --- |
| Convert to | AAC (`.m4a`) | AAC `.m4a`, MP3 `.mp3` (libmp3lame), Opus `.opus` (libopus), FLAC `.flac` (lossless) or AC3 `.ac3`. |
| Bitrate | 256k | Lossy targets only. |
| Channels | Keep | Keep, stereo or mono. AC3 downmixes sources with more than 5.1 channels. |
| Skip files already in the target codec | on | |
| File extensions | `.flac,.wav,.mp3,.m4a,.aac,.ogg,.opus,.wma,.aiff,.aif,.ape,.wv` | |

Tags are kept, and cover art is kept for AAC, MP3 and FLAC. The output takes the target's
extension (`Song.flac` → `Song.m4a`), and each result is checked for an audio stream with the
source's duration.

## Secondary output (FFmpeg plugin)

The FFmpeg plugin can produce a second video file in the same job, for older TVs, phones or
low-bandwidth streaming. It is **off by default**, and saved configurations from earlier
versions keep producing exactly the same single output.

Turn on **Settings → Plugins → FFmpeg → Settings → Secondary output → Also create a secondary,
more compatible copy**. The remaining options appear only once it is on:

| Option | Default | Notes |
| --- | --- | --- |
| File-name suffix | `.compat` | Added before the extension: `Movie.mkv` → `Movie.compat.mp4`. Letters, digits, space and `. _ - ( ) [ ]` only (max 40); it can't be empty. |
| Video codec | H.264 | H.264, HEVC, AV1, or *Same as main output*. |
| Container | MP4 | MP4, MKV, or *Same as main output*. |
| Quality | 23 | CRF / QP / CQ for the secondary encode. |
| Audio | AAC stereo 160k | Or *Same as main output*. |
| Downscale the secondary copy | off | When on, **Target size** appears: 1440p, 1080p, 720p (default) or 480p. |
| Extra output arguments (secondary) | empty | Advanced; the main output's extra arguments are not applied. |

How it behaves:

- The secondary copy is encoded **from the original source** after the main output, never from
  the main output, so quality loss doesn't compound. Hardware acceleration follows the main
  setting. Subtitles, chapters and metadata are handled the same way as for the main output
  (text subtitles become `mov_text` in MP4; image subtitles can't go into MP4 and are dropped).
- **Downscaling** fits the video inside the target box (e.g. 1280×720) while keeping the aspect
  ratio and even dimensions. Smaller sources are never upscaled. Portrait or rotated video is
  fitted by its displayed size: a 1080×1920 phone video becomes 404×720.
- **All or nothing.** If either encode fails or the job is cancelled, neither file is
  delivered and the scratch files are removed. The failure reason says which encode failed,
  e.g. `secondary output failed (main output discarded): ffmpeg exited with code 8: …`.
- **Collisions.** A suffix that would make the secondary file overwrite the main output or the
  source is rejected when you save the settings, and checked again before anything is moved.
  Any existing file with the secondary name in the destination folder is replaced, the same
  as the main output.
- **Nodes.** This works in all transfer modes. Network nodes upload both files and KyberForge
  moves them together. Shared nodes write both into the library.
- **Visibility.** The job drawer lists every output under **Outputs** with its role,
  resolution, codec and a *Downscaled* tag. The completion note gets an extra part, e.g.
  `· + secondary Movie.compat.mp4 (1280x720 downscaled, 812 MiB)`. The API and the dashboard
  push include an `outputs` array.
- When the main output is skipped (**Skip files already in the target codec**), the whole job is
  skipped and no secondary copy is made.

## Custom root CA (internal HTTPS)

If KyberForge talks to HTTPS services that use certificates from your own CA, it needs to trust
that CA. This covers a dashboard like `https://movierip.example.com`, a private plugin
repository, and a coordinator behind a reverse proxy. Without it you get:

```
connection failed: tls: failed to verify certificate: x509: certificate signed by unknown authority
(issued by "CN=Homelab Root CA") — the server's certificate is signed by a CA this KyberForge doesn't trust. …
```

Put your **root CA** certificate (PEM) in a `certs` folder next to your compose file, mount it
read-only, and point `CUSTOM_CA_CERT` at it. This works on the coordinator and on worker nodes:

```yaml
    environment:
      - CUSTOM_CA_CERT=/certs/homelab-root.pem
    volumes:
      - ./certs:/certs:ro
```

That is the only setting.

- **Several CAs:** put them all in that one PEM file.
- **DER files:** convert first with
  `openssl x509 -inform der -in ca.cer -out certs/homelab-root.pem`.

What happens at startup:

- The entrypoint checks each certificate in the file (logging its subject and expiry), then adds it
  to the system store with `update-ca-certificates` before dropping root.
- **The public roots are kept**, so GitHub plugin repositories, proxy.golang.org and other public
  HTTPS endpoints keep working.
- If the container runs non-root (`user:`) or with `read_only: true`, the same setting is applied
  through a merged bundle at `/config/ca-bundle.pem` instead.
- **Settings → About → Custom CA certificates** shows the CA, its expiry, and whether it is trusted.
  These mistakes are reported there and as dashboard warnings:
  - a wrong path
  - a directory instead of a file
  - a DER file
  - an expired CA
  - a server certificate instead of the CA
- Don't set `SSL_CERT_FILE` yourself: it *replaces* the public roots. KyberForge warns if it is set.

## API

The REST API, the SSE event stream, the node protocol and the dashboard push payload are
documented in [`api/README.md`](api/README.md).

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
| `KF_BUILDER` | `off` | `local` enables **Build now** in the UI (requires Go 1.24+ on PATH) |
| `KF_BUILDER_CORE_DIR` | — | build from a local KyberForge checkout instead of the module proxy |
| `KF_WEB_DIR` | `/usr/share/kyberforge/web` | UI files used when the binary has no embedded UI (kfbuild proxy builds) |
| `CUSTOM_CA_CERT` | — | path of a PEM file with your root CA (e.g. `/certs/homelab-root.pem` with `./certs:/certs:ro`), trusted on top of the public roots (see [Custom root CA](#custom-root-ca-internal-https)) |
| `KF_DEFAULT_REPO` | official repo URL | default plugin repository (`/config/plugins` holds installed packages) |
| `KF_FFMPEG`, `KF_FFPROBE` | from `PATH` | override binary paths |
| `KF_DELIVERY_VISIBILITY_WAIT` | `3s` | main server: how long to keep re-checking a file a shared-mode node reports before rejecting it (`0` = check once). See [Delivery checks](#delivery-checks-and-automatic-pause). |
| `KF_DELIVERY_FAILURE_PAUSE` | `2` | main server: pause a node's workers after this many consecutive shared-mode deliveries it can't see (`0` = never) |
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
