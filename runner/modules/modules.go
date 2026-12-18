// Package modules describes compiled plugin modules: which are linked into the
// running binary (from Go build info), the catalogue of modules that could be,
// and the user's build plan. Selecting a module only edits the plan; it takes
// effect after a rebuild (kfbuild / image build) and restart.
//
// This package must never import a plugin module, or it would be compiled in.
package modules

import (
	"fmt"
	"reflect"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"

	"github.com/novapixel1010/kyberforge/internal/version"
	"github.com/novapixel1010/kyberforge/runner/plugin"
)

// CoreModule is the Go module path of KyberForge itself.
const CoreModule = "github.com/novapixel1010/kyberforge"

// Spec describes a module that can be added to a build.
type Spec struct {
	Path        string   `json:"path"` // Go import path passed to --with
	Name        string   `json:"name"`
	Version     string   `json:"version"` // suggested version; "" follows the core version
	Author      string   `json:"author"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"` // Markdown
	Tags        []string `json:"tags"`
	PluginIDs   []string `json:"plugin_ids"`
	Options     []string `json:"options"`
	Requires    []string `json:"requires"`
	Platforms   []string `json:"platforms"`
	GPUs        []string `json:"gpus"`
	Homepage    string   `json:"homepage"`
	Standard    bool     `json:"standard"` // part of the official build
}

// IsCore reports whether path is a package inside the KyberForge module.
func IsCore(path string) bool { return path == CoreModule || strings.HasPrefix(path, CoreModule+"/") }

// Core lists modules shipped in the KyberForge repository. Metadata is static
// on purpose: importing the packages here would link them into every build.
var Core = []Spec{
	{
		Path: CoreModule + "/runner/plugin/ffmpeg", Name: "FFmpeg Video Transcoder", Author: "KyberForge", Standard: true,
		Summary:   "Transcode video to HEVC, H.264 or AV1 in software or with VAAPI, Intel QSV or NVIDIA NVENC.",
		Tags:      []string{"video", "transcode"},
		PluginIDs: []string{"ffmpeg"}, Requires: []string{"ffmpeg", "ffprobe"},
		Platforms: []string{"linux/amd64", "linux/arm64"}, GPUs: []string{"Intel (VAAPI/QSV)", "AMD (VAAPI)", "NVIDIA (NVENC)"},
		Options: []string{"Video codec", "Hardware acceleration", "Render device", "CPU fallback", "Speed preset", "Quality (CRF/QP/CQ)",
			"Downscale", "Skip files already in target codec", "Audio codec & bitrate", "Subtitles", "Output container", "File extensions", "Extra arguments"},
		Description: "# FFmpeg Video Transcoder\n\nThe standard KyberForge module. It probes each file with FFprobe and transcodes the video stream while copying " +
			"(or re-encoding) audio, subtitles, chapters and attachments.\n\n- **Codecs:** HEVC, H.264, AV1\n- **Acceleration:** software, VAAPI, Intel QSV, NVIDIA NVENC, " +
			"with optional CPU fallback when a node lacks the selected GPU\n- **Verification:** every output is re-probed and its duration checked before it replaces anything\n\n" +
			"Included in the official image. Removing it produces a binary that cannot transcode video.",
	},
	{
		Path: CoreModule + "/runner/plugin/lz4", Name: "LZ4 Compression", Author: "KyberForge",
		Summary:   "Compress matching files to .lz4 or decompress .lz4 archives with the lz4 CLI.",
		Tags:      []string{"compression"},
		PluginIDs: []string{"lz4"}, Requires: []string{"lz4"},
		Platforms: []string{"linux/amd64", "linux/arm64"}, GPUs: []string{},
		Options: []string{"Mode (compress / decompress)", "Compression level 1–12", "File patterns"},
		Description: "# LZ4 Compression\n\nA non-media task module. It shows that the queue, node protocol and UI are task-agnostic.\n\n" +
			"- Compress files matching glob patterns (for example `*.log,*.tar`) with LZ4 or LZ4-HC\n- Or decompress `.lz4` archives\n- Progress is measured from bytes read\n\n" +
			"The `lz4` binary is already in the official image, so nothing else needs installing.",
	},
	{
		Path: CoreModule + "/runner/plugin/audio", Name: "FFmpeg Audio Converter", Author: "KyberForge",
		Summary:   "Convert music and other audio-only files to AAC, MP3, Opus, FLAC or AC3, keeping tags and cover art.",
		Tags:      []string{"audio", "music", "transcode"},
		PluginIDs: []string{"audio"}, Requires: []string{"ffmpeg", "ffprobe"},
		Platforms: []string{"linux/amd64", "linux/arm64"}, GPUs: []string{},
		Options: []string{"Convert to (AAC / MP3 / Opus / FLAC / AC3)", "Bitrate", "Channels", "Skip files already in target codec", "File extensions"},
		Description: "# FFmpeg Audio Converter\n\nFor music libraries: converts audio-only files (FLAC, WAV, MP3, M4A, Ogg, WMA, AIFF, APE, WavPack …) " +
			"and leaves anything with a real video stream to the video module.\n\n" +
			"- **AAC (.m4a)** with `libfdk_aac` when the node's FFmpeg includes it, otherwise FFmpeg's native `aac`\n" +
			"- **MP3** (`libmp3lame`), **Opus** (`libopus`), **FLAC** (lossless) and **AC3 / Dolby Digital** (5.1 maximum; larger layouts are downmixed)\n" +
			"- Tags are kept, and cover art is kept for M4A, MP3 and FLAC\n- Every output is re-probed and its duration checked\n\n" +
			"Runs on the CPU and needs only `ffmpeg` and `ffprobe`, which are already in the official image.",
	},
}

// Running is a module linked into this binary.
type Running struct {
	Path      string   `json:"path"`
	Module    string   `json:"module"`
	Version   string   `json:"version"`
	Replace   string   `json:"replace,omitempty"`
	PluginIDs []string `json:"plugin_ids"`
	Core      bool     `json:"core"`
}

// RunningModules lists modules compiled into this binary, resolved to their
// Go module and version through the embedded build info.
func RunningModules() []Running {
	bi, _ := debug.ReadBuildInfo()
	byPkg := map[string]*Running{}
	for _, e := range plugin.Modules() {
		t := reflect.TypeOf(e)
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		pkg := t.PkgPath()
		r, ok := byPkg[pkg]
		if !ok {
			r = &Running{Path: pkg, PluginIDs: []string{}}
			r.Module, r.Version, r.Replace = resolveModule(bi, pkg)
			r.Core = IsCore(pkg)
			byPkg[pkg] = r
		}
		r.PluginIDs = append(r.PluginIDs, e.Manifest().ID)
	}
	out := make([]Running, 0, len(byPkg))
	for _, r := range byPkg {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// CoreVersion is the version of the KyberForge core in this binary, usable
// as a `go get` version: a release tag, a pseudo-version, or "latest".
func CoreVersion() string {
	v, _, _ := strings.Cut(version.Version, "+") // drop build metadata such as "+custom"
	if v != "" && v != "dev" {
		if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		if semverRe.MatchString(v) {
			return v
		}
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		cand := ""
		if bi.Main.Path == CoreModule {
			cand = bi.Main.Version
		}
		for _, d := range bi.Deps {
			if d.Path == CoreModule {
				cand = d.Version
			}
		}
		cand = strings.TrimSuffix(cand, "+dirty")
		if cand != "" && cand != "(devel)" {
			return cand
		}
	}
	return "latest"
}

func resolveModule(bi *debug.BuildInfo, pkg string) (mod, ver, replace string) {
	if bi == nil {
		return "", "unknown", ""
	}
	best := ""
	consider := func(p string) bool {
		if (pkg == p || strings.HasPrefix(pkg, p+"/")) && len(p) > len(best) {
			best = p
			return true
		}
		return false
	}
	if consider(bi.Main.Path) {
		mod, ver = bi.Main.Path, bi.Main.Version
	}
	for _, d := range bi.Deps {
		if consider(d.Path) {
			mod, ver, replace = d.Path, d.Version, ""
			if d.Replace != nil {
				replace = d.Replace.Path
				if v := d.Replace.Version; v != "" && v != "(devel)" {
					replace += "@" + v
				} else {
					ver = "local" // replaced by a local directory
				}
			}
		}
	}
	if mod == CoreModule || mod == bi.Main.Path {
		ver = CoreVersion()
	}
	if ver == "" {
		ver = "(devel)"
	}
	return mod, ver, replace
}

var semverRe = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

var (
	pathRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]{2,}(/[A-Za-z0-9._~+-]+)+$`)
	versionRe = regexp.MustCompile(`^(latest|v\d+\.\d+\.\d+([-+][0-9A-Za-z.+-]+)?|[0-9a-f]{7,40}|[A-Za-z0-9][A-Za-z0-9._/-]{0,99})$`)
)

// ValidatePath checks a Go import path for use with --with.
func ValidatePath(p string) error {
	if !pathRe.MatchString(p) || strings.Contains(p, "..") {
		return fmt.Errorf("%q is not a valid Go module/import path (expected e.g. github.com/you/kf-plugin)", p)
	}
	return nil
}

// ValidateVersion checks a module version, tag, branch or commit.
func ValidateVersion(v string) error {
	if v != "" && !versionRe.MatchString(v) {
		return fmt.Errorf("%q is not a valid module version (use latest, vX.Y.Z, a branch or a commit)", v)
	}
	return nil
}
