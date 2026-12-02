# KyberForge plugin repository

This folder is the **official plugin repository**. KyberForge seeds it as the
default repository:

```
https://raw.githubusercontent.com/novapixel1010/kyberforge/main/repo/repo.json
```

`repo.json` and `dist/*.zip` are generated. Don't edit them by hand. Rebuild them after
changing anything in `plugins/`:

```bash
go run ./cmd/kf-repo -src repo/plugins -out repo
```

You can host your own repository the same way. Build it with `kf-repo -name "My Repo"`, serve
the output folder over HTTP(S), and add the `repo.json` URL in **Settings → Plugins → Install
Plugin from Repo → Manage Repositories**.

## Compiled Go modules

A `repo.json` can also advertise compiled plugin modules. These are added to the Plugins tab's
module catalogue and take effect only after a rebuild:

```json
{
  "name": "Homelab Modules",
  "modules": [
    {
      "path": "github.com/you/kf-plugin-whisper",
      "name": "Whisper Subtitles",
      "version": "v1.2.0",
      "author": "you",
      "summary": "…",
      "description": "# Markdown…",
      "tags": ["audio"],
      "plugin_ids": ["whisper"],
      "options": ["Model size", "Language"],
      "requires": ["whisper-cli"],
      "platforms": ["linux/amd64"],
      "gpus": ["NVIDIA (CUDA)"],
      "homepage": "https://…"
    }
  ]
}
```

A repository may contain `plugins`, `modules` or both. Module entries with an invalid path or
version are skipped and reported as warnings.

## Package layout

```
plugins/<id>/
  plugin.json      manifest (required; info.json is also accepted)
  run.sh           entrypoint named in exec.command
  description.md   long description shown in the Info drawer (optional)
  changelog.md     "## 1.2.0 - 2026-12-01" headings + bullets → version history (optional)
  icon.svg         inlined into repo.json as the card icon (optional)
```

## Manifest (`plugin.json`)

| Field | Purpose |
| --- | --- |
| `id` | `^[a-z0-9][a-z0-9._-]{1,63}$`. Must match the folder name and must not clash with a built-in plugin. |
| `name`, `version`, `author`, `summary`, `tags` | Shown on marketplace cards. Tags drive the tag filter. |
| `requires` | Binaries the node needs. A node only claims jobs for plugins whose requirements it has. |
| `platforms`, `gpus` | Informational; shown in the Info drawer. |
| `exec.command` | Command to run, e.g. `["bash", "run.sh"]`. Arguments naming package files are resolved to absolute paths. |
| `exec.timeout_minutes` | Hard timeout. The whole process group is killed when it expires. |
| `match.extensions`, `match.require_video`, `match.skip_codecs` | Which library files the plugin accepts. A config field named `extensions` overrides `match.extensions`. |
| `fields` | Settings schema rendered in the UI: `string`, `int` (min/max), `bool`, `select` (options), with optional `help`, `group` and `show_if`. |

## Runtime protocol

The task is passed as JSON on stdin and as environment variables:

| Variable | Contents |
| --- | --- |
| `KF_INPUT` | input file (absolute path) |
| `KF_WORKDIR` | private scratch directory; the process also runs here |
| `KF_PLUGIN_DIR` | the installed package directory |
| `KF_REL_PATH` | path relative to the library root |
| `KF_DURATION` | media duration in seconds, when known |
| `KF_PROBE` | FFprobe data as JSON |
| `KF_CONFIG` | the plugin's settings as JSON |
| `KF_CFG_<KEY>` | each setting, with the key upper-cased |
| `KF_JOB_ID` | the job's ID |

Report back on stdout:

```
KF stage encoding
KF progress 0.42
KF log warn something worth knowing
KF result {"output":"Movie.mp4","name":"Movie.mp4","note":"remuxed","skipped":false}
```

- `output` must be a file inside `KF_WORKDIR`. KyberForge moves it into the destination library
  as `name`.
- A non-zero exit, a missing `KF result` line, or an output path outside the work directory
  fails the job. The failure reason and captured stderr appear in the job's log drawer.

## Install pipeline

On the coordinator:

1. Download with a 200 MiB limit.
2. Verify the SHA-256 checksum from `repo.json`.
3. Check that the manifest's id and version match the repository entry.
4. Validate every archive entry before extracting anything. Absolute paths, `..` traversal
   (Zip Slip), symlinks and special files are rejected, and extraction is capped at
   500 MiB / 2000 files.
5. Extract to a staging directory, then atomically swap it into `/config/plugins/<id>`.
6. Register the plugin in SQLite.

Worker nodes receive the desired package set (id, version, sha256) with every heartbeat. They
download the archive from the coordinator, verify the checksum and install it with the same
checks. A node only claims jobs for a repository plugin once its synced version matches the
coordinator's.
