// Package audio is an audio-only FFmpeg module for music libraries: it
// converts audio files (FLAC, WAV, MP3, …) to AAC, MP3, Opus, FLAC or AC3,
// keeping tags and cover art where the target format supports them.
package audio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/ffenc"
	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/runner/proc"
)

// ID is the plugin identifier.
const ID = "audio"

// Binary is the ffmpeg executable name or path (shared with KF_FFMPEG).
var Binary = "ffmpeg"

func init() {
	if v := os.Getenv("KF_FFMPEG"); v != "" {
		Binary = v
	}
	plugin.RegisterModule(New())
}

// Plugin converts audio files.
type Plugin struct{}

// New returns the audio plugin.
func New() *Plugin { return &Plugin{} }

// target describes one output format.
type target struct {
	ext     string // output extension
	codec   string // probe codec name used for "already in target" checks
	lossy   bool   // uses the bitrate setting
	covers  bool   // container can carry cover art
	encoder func() (string, string)
}

var targets = map[string]target{
	"aac": {ext: ".m4a", codec: "aac", lossy: true, covers: true, encoder: func() (string, string) {
		enc, fallback := ffenc.AAC(Binary)
		if fallback {
			return enc, ffenc.FallbackNote
		}
		return enc, ""
	}},
	"mp3":  {ext: ".mp3", codec: "mp3", lossy: true, covers: true, encoder: fixed("libmp3lame")},
	"opus": {ext: ".opus", codec: "opus", lossy: true, encoder: fixed("libopus")},
	"flac": {ext: ".flac", codec: "flac", covers: true, encoder: fixed("flac")},
	"ac3":  {ext: ".ac3", codec: "ac3", lossy: true, encoder: fixed("ac3")},
}

func fixed(enc string) func() (string, string) { return func() (string, string) { return enc, "" } }

// Manifest implements plugin.Executor.
func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		ID:          ID,
		Name:        "FFmpeg Audio Converter",
		Version:     "1.0.0",
		Description: "Convert music and other audio-only files to AAC, MP3, Opus, FLAC or AC3, keeping tags and cover art.",
		Author:      "KyberForge",
		Builtin:     true,
		Requires:    []string{"ffmpeg", "ffprobe"},
		Tags:        []string{"audio", "music", "transcode"},
		Fields: []plugin.Field{
			{Key: "target_codec", Label: "Convert to", Type: plugin.FieldSelect, Default: "aac", Group: "Audio",
				Options: []plugin.Option{{Value: "aac", Label: "AAC (.m4a)"}, {Value: "mp3", Label: "MP3 (.mp3)"}, {Value: "opus", Label: "Opus (.opus)"},
					{Value: "flac", Label: "FLAC (.flac, lossless)"}, {Value: "ac3", Label: "AC3 / Dolby Digital (.ac3)"}},
				Note: &plugin.FieldNote{Label: "Encoder", From: "target_codec", Map: map[string]string{
					"aac": "libfdk_aac (falls back to aac if FFmpeg lacks it)", "mp3": "libmp3lame", "opus": "libopus", "flac": "flac", "ac3": "ac3"}}},
			{Key: "bitrate", Label: "Bitrate", Type: plugin.FieldString, Default: "256k", Group: "Audio",
				Help:   "e.g. 256k for AAC, 320k for MP3, 160k for Opus, 448k–640k for AC3 (AC3 maximum 640k).",
				ShowIf: map[string][]string{"target_codec": {"aac", "mp3", "opus", "ac3"}}},
			{Key: "channels", Label: "Channels", Type: plugin.FieldSelect, Default: "keep", Group: "Audio",
				Options: []plugin.Option{{Value: "keep", Label: "Keep source channels"}, {Value: "2", Label: "Stereo"}, {Value: "1", Label: "Mono"}}},
			{Key: "skip_if_target", Label: "Skip files already in the target codec", Type: plugin.FieldBool, Default: true, Group: "Audio"},
			{Key: "extensions", Label: "File extensions", Type: plugin.FieldString, Default: ".flac,.wav,.mp3,.m4a,.aac,.ogg,.opus,.wma,.aiff,.aif,.ape,.wv", Group: "Files",
				Help: "Comma-separated list of extensions this plugin picks up. Files with a video stream (other than cover art) are left to video plugins."},
		},
	}
}

// Accepts implements plugin.Executor.
func (p *Plugin) Accepts(c plugin.Candidate, cfg plugin.Config) (bool, string) {
	if !extAllowed(c.Ext, cfg.String("extensions")) {
		return false, "extension not handled by the audio plugin"
	}
	if c.Probe == nil {
		return false, "not probed as media"
	}
	if c.Probe.HasVideo() {
		return false, "has a video stream (left to video plugins)"
	}
	codec := audioCodec(c.Probe)
	if codec == "" {
		return false, "no audio stream"
	}
	if t, ok := targets[cfg.String("target_codec")]; ok && cfg.Bool("skip_if_target") && codec == t.codec {
		return false, "already " + codec
	}
	return true, ""
}

func audioCodec(info *probe.Info) string {
	for _, s := range info.Streams {
		if s.CodecType == "audio" {
			return s.CodecName
		}
	}
	return ""
}

func extAllowed(ext, list string) bool {
	for _, e := range strings.Split(list, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if e == ext {
			return true
		}
	}
	return false
}

// BuildArgs constructs the ffmpeg command line; srcChannels is the source's
// channel count (0 if unknown). Exposed for tests.
func BuildArgs(in, out string, cfg plugin.Config, encoder string, srcChannels int) []string {
	t := targets[cfg.String("target_codec")]
	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "warning", "-nostats", "-progress", "pipe:1",
		"-i", in, "-map", "0:a:0", "-map_metadata", "0"}
	if t.covers {
		// Cover art is exposed as a video stream; keep it as an attached picture.
		args = append(args, "-map", "0:v?", "-c:v", "copy", "-disposition:v", "attached_pic")
	} else {
		args = append(args, "-vn")
	}
	args = append(args, "-c:a", encoder)
	if t.lossy {
		args = append(args, "-b:a", cfg.String("bitrate"))
	}
	if ch := cfg.String("channels"); ch == "1" || ch == "2" {
		args = append(args, "-ac", ch)
	} else if cfg.String("target_codec") == "ac3" && srcChannels > 6 {
		args = append(args, "-ac", "6") // AC3 carries at most 5.1
	}
	if cfg.String("target_codec") == "mp3" {
		args = append(args, "-id3v2_version", "3")
	}
	if t.ext == ".m4a" {
		args = append(args, "-movflags", "+faststart")
	}
	return append(args, out)
}

// Execute implements plugin.Executor.
func (p *Plugin) Execute(ctx context.Context, t *plugin.Task, r plugin.Reporter) (*plugin.Result, error) {
	cfg := t.Config
	tgt, ok := targets[cfg.String("target_codec")]
	if !ok {
		return nil, &plugin.Error{Reason: fmt.Sprintf("unknown target codec %q", cfg.String("target_codec"))}
	}
	info := t.Probe
	if info == nil {
		r.Stage("probing")
		var err error
		if info, _, err = probe.File(ctx, t.InputPath); err != nil {
			return nil, &plugin.Error{Reason: err.Error()}
		}
	}
	src := audioCodec(info)
	if src == "" {
		return nil, &plugin.Error{Reason: "input has no audio stream"}
	}
	if cfg.Bool("skip_if_target") && src == tgt.codec {
		return &plugin.Result{Skipped: true, Note: "already " + src + ", nothing to do"}, nil
	}
	enc, warn := tgt.encoder()
	if warn != "" {
		r.Log("warn", warn)
	}
	base := strings.TrimSuffix(filepath.Base(t.InputPath), filepath.Ext(t.InputPath))
	name := base + tgt.ext
	out := filepath.Join(t.WorkDir, name)
	if filepath.Clean(out) == filepath.Clean(t.InputPath) {
		out = filepath.Join(t.WorkDir, base+".kf"+tgt.ext)
	}
	args := BuildArgs(t.InputPath, out, cfg, enc, firstAudioChannels(info))
	r.Log("info", "ffmpeg "+strings.Join(args, " "))
	r.Stage("encoding")
	r.Progress(0)

	cmd := exec.CommandContext(ctx, Binary, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	stderr := proc.NewTail(32 * 1024)
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, &plugin.Error{Reason: fmt.Sprintf("could not start ffmpeg: %v", err)}
	}
	parseProgress(stdout, info.Duration, r)
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return nil, &plugin.Error{Reason: fmt.Sprintf("ffmpeg exited with code %d: %s", code, stderr.ErrorLines(3)), LogTail: stderr.String()}
	}

	r.Stage("verifying")
	oi, _, err := probe.File(ctx, out)
	if err != nil {
		return nil, &plugin.Error{Reason: "output verification failed: " + err.Error(), LogTail: stderr.String()}
	}
	if audioCodec(oi) == "" {
		return nil, &plugin.Error{Reason: "output verification failed: no audio stream in output", LogTail: stderr.String()}
	}
	if info.Duration > 0 && oi.Duration > 0 && math.Abs(info.Duration-oi.Duration) > math.Max(2, info.Duration*0.02) {
		return nil, &plugin.Error{Reason: fmt.Sprintf("output verification failed: duration %.1fs differs from source %.1fs", oi.Duration, info.Duration), LogTail: stderr.String()}
	}
	note := fmt.Sprintf("%s → %s (%s) in %s", src, audioCodec(oi), enc, time.Since(start).Round(time.Second))
	return &plugin.Result{OutputPath: out, OutputName: name, Note: note, Codec: audioCodec(oi)}, nil
}

func firstAudioChannels(info *probe.Info) int {
	for _, s := range info.Streams {
		if s.CodecType == "audio" {
			return s.Channels
		}
	}
	return 0
}

// parseProgress consumes `-progress pipe:1` output and reports a fraction.
func parseProgress(rd io.Reader, duration float64, r plugin.Reporter) {
	sc := bufio.NewScanner(rd)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "out_time_us", "out_time_ms": // both are microseconds in ffmpeg
			us, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err == nil && duration > 0 && us > 0 {
				r.Progress(math.Min(0.999, float64(us)/1e6/duration))
			}
		case "progress":
			if v == "end" {
				r.Progress(1)
			}
		}
	}
}
