// Package ffmpeg is the built-in video transcoding plugin.
package ffmpeg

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

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/runner/proc"
)

// ID is the plugin identifier.
const ID = "ffmpeg"

// Binary is the ffmpeg executable name or path.
var Binary = "ffmpeg"

func init() { plugin.RegisterModule(New()) }

// Plugin transcodes video with FFmpeg.
type Plugin struct{}

// New returns the FFmpeg plugin.
func New() *Plugin { return &Plugin{} }

var hwShow = map[string][]string{"hw_accel": {"vaapi", "qsv"}}

// Manifest implements plugin.Executor.
func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		ID:          ID,
		Name:        "FFmpeg Video Transcoder",
		Version:     "1.0.0",
		Description: "Transcode video libraries to HEVC, H.264 or AV1 with optional VAAPI, Intel QSV or NVIDIA NVENC hardware acceleration.",
		Author:      "KyberForge",
		Builtin:     true,
		Default:     true,
		Requires:    []string{"ffmpeg", "ffprobe"},
		Tags:        []string{"video", "transcode"},
		Fields: []plugin.Field{
			{Key: "target_codec", Label: "Video codec", Type: plugin.FieldSelect, Default: "av1", Group: "Video",
				Options: []plugin.Option{{Value: "hevc", Label: "HEVC / H.265"}, {Value: "h264", Label: "H.264 / AVC"}, {Value: "av1", Label: "AV1"}}},
			{Key: "hw_accel", Label: "Hardware acceleration", Type: plugin.FieldSelect, Default: "none", Group: "Video",
				Help:    "CPU encodes in software on any node. GPU options decode and encode on the GPU and need /dev/dri (VAAPI/QSV) or the NVIDIA runtime (NVENC) passed into the container.",
				Note:    &plugin.FieldNote{Label: "Encoder", From: "target_codec", Map: cpuEncoders(), ShowIf: map[string][]string{"hw_accel": {"none"}}},
				Options: []plugin.Option{{Value: "none", Label: "CPU (software)"}, {Value: "vaapi", Label: "VAAPI (Intel / AMD)"}, {Value: "qsv", Label: "Intel Quick Sync (QSV)"}, {Value: "nvenc", Label: "NVIDIA NVENC"}}},
			{Key: "hw_device", Label: "Render device", Type: plugin.FieldString, Default: "/dev/dri/renderD128", Group: "Video", ShowIf: hwShow,
				Help: "DRM render node used for VAAPI / QSV."},
			{Key: "hw_fallback", Label: "Fall back to CPU when the node lacks the selected GPU", Type: plugin.FieldBool, Default: true, Group: "Video",
				Help: "When off, jobs fail with an explicit reason instead of silently encoding in software."},
			{Key: "preset", Label: "Speed preset", Type: plugin.FieldSelect, Default: "medium", Group: "Video",
				Help:    "Mapped to the matching preset for each encoder (x264/x265 names, SVT-AV1 numbers, NVENC p1–p7).",
				Options: []plugin.Option{{Value: "veryfast", Label: "Very fast"}, {Value: "faster", Label: "Faster"}, {Value: "fast", Label: "Fast"}, {Value: "medium", Label: "Medium"}, {Value: "slow", Label: "Slow"}, {Value: "slower", Label: "Slower"}}},
			{Key: "quality", Label: "Quality (CRF / QP / CQ)", Type: plugin.FieldInt, Default: 23, Min: plugin.IntPtr(0), Max: plugin.IntPtr(63), Group: "Video",
				Help: "Lower is higher quality and larger files. 18–28 is typical."},
			{Key: "max_height", Label: "Downscale to", Type: plugin.FieldSelect, Default: "none", Group: "Video",
				Options: []plugin.Option{{Value: "none", Label: "Keep source resolution"}, {Value: "2160", Label: "2160p"}, {Value: "1440", Label: "1440p"}, {Value: "1080", Label: "1080p"}, {Value: "720", Label: "720p"}, {Value: "480", Label: "480p"}}},
			{Key: "skip_if_target", Label: "Skip files already in the target codec", Type: plugin.FieldBool, Default: true, Group: "Video"},
			{Key: "audio_codec", Label: "Audio", Type: plugin.FieldSelect, Default: "copy", Group: "Audio & subtitles",
				Options: []plugin.Option{{Value: "copy", Label: "Copy (passthrough)"}, {Value: "aac", Label: "AAC"}, {Value: "opus", Label: "Opus"}}},
			{Key: "audio_bitrate", Label: "Audio bitrate", Type: plugin.FieldString, Default: "192k", Group: "Audio & subtitles",
				ShowIf: map[string][]string{"audio_codec": {"aac", "opus"}}},
			{Key: "subtitles", Label: "Subtitles", Type: plugin.FieldSelect, Default: "copy", Group: "Audio & subtitles",
				Help:    "MP4 only supports text subtitles; image-based tracks (PGS/VobSub) are dropped for MP4 output.",
				Options: []plugin.Option{{Value: "copy", Label: "Keep"}, {Value: "drop", Label: "Remove"}}},
			{Key: "container", Label: "Output container", Type: plugin.FieldSelect, Default: "mkv", Group: "Output",
				Options: []plugin.Option{{Value: "mkv", Label: "Matroska (.mkv)"}, {Value: "mp4", Label: "MPEG-4 (.mp4)"}}},
			{Key: "extensions", Label: "File extensions", Type: plugin.FieldString, Default: ".mkv,.mp4,.m4v,.avi,.mov,.wmv,.ts,.m2ts,.webm,.flv,.mpg,.mpeg", Group: "Output",
				Help: "Comma-separated list of extensions this plugin will pick up from the library."},
			{Key: "extra_args", Label: "Extra output arguments", Type: plugin.FieldString, Default: "", Group: "Output", Placeholder: "-pix_fmt yuv420p10le -preset 6",
				Help: "Advanced. These arguments are appended before the output path. Separate each argument and its value with a space, e.g. -pix_fmt yuv420p10le -preset 6 (not -pix_fmt=yuv420p10le)."},
		},
	}
}

// Accepts implements plugin.Executor.
func (p *Plugin) Accepts(c plugin.Candidate, cfg plugin.Config) (bool, string) {
	if !extAllowed(c.Ext, cfg.String("extensions")) {
		return false, "extension not handled by ffmpeg plugin"
	}
	if !c.Probe.HasVideo() {
		return false, "no video stream"
	}
	if cfg.Bool("skip_if_target") && sameCodec(c.Probe.Codec, cfg.String("target_codec")) && !needsScale(c.Probe.Height, cfg) {
		return false, "already " + c.Probe.Codec
	}
	return true, ""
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

func sameCodec(src, target string) bool {
	src = strings.ToLower(src)
	switch target {
	case "hevc":
		return src == "hevc" || src == "h265"
	case "h264":
		return src == "h264"
	case "av1":
		return src == "av1"
	}
	return false
}

func needsScale(h int, cfg plugin.Config) bool {
	mh, _ := strconv.Atoi(cfg.String("max_height"))
	return mh > 0 && h > mh
}

// cpuEncoders maps each target codec to the software encoder used for it, so
// the settings form can show "Encoder: …" under the CPU option.
func cpuEncoders() map[string]string {
	m := map[string]string{}
	for _, c := range []string{"hevc", "h264", "av1"} {
		m[c] = encoderFor(c, "none")
	}
	return m
}

// encoderFor returns the ffmpeg encoder name for codec/accel.
func encoderFor(codec, accel string) string {
	switch accel {
	case "vaapi":
		return codec + "_vaapi"
	case "qsv":
		return codec + "_qsv"
	case "nvenc":
		return codec + "_nvenc"
	}
	switch codec {
	case "h264":
		return "libx264"
	case "av1":
		return "libsvtav1"
	default:
		return "libx265"
	}
}

func hasString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// resolveAccel checks the node can actually do the requested acceleration.
func resolveAccel(cfg plugin.Config, hw plugin.Hardware) (accel string, warn string, err error) {
	accel = cfg.String("hw_accel")
	if accel == "" || accel == "none" {
		return "none", "", nil
	}
	enc := encoderFor(cfg.String("target_codec"), accel)
	var problem string
	switch accel {
	case "vaapi", "qsv":
		dev := cfg.String("hw_device")
		if _, statErr := os.Stat(dev); statErr != nil {
			problem = fmt.Sprintf("render device %s is not available on this node (pass /dev/dri into the container)", dev)
		}
	case "nvenc":
		if len(hw.NvidiaGPUs) == 0 {
			problem = "no NVIDIA GPU detected on this node (use the nvidia runtime / gpu capability)"
		}
	}
	if problem == "" && len(hw.HWEncoders) > 0 && !hasString(hw.HWEncoders, enc) {
		problem = fmt.Sprintf("ffmpeg on this node does not provide the %s encoder", enc)
	}
	if problem == "" {
		return accel, "", nil
	}
	if cfg.Bool("hw_fallback") {
		return "none", fmt.Sprintf("%s requested but %s; falling back to software encoding", strings.ToUpper(accel), problem), nil
	}
	return "", "", fmt.Errorf("%s requested but %s", strings.ToUpper(accel), problem)
}

var textSubs = map[string]bool{"subrip": true, "srt": true, "ass": true, "ssa": true, "mov_text": true, "webvtt": true, "text": true}

func presetFor(enc, preset string) []string {
	switch {
	case enc == "libx264" || enc == "libx265" || strings.HasSuffix(enc, "_qsv"):
		return []string{"-preset", preset}
	case enc == "libsvtav1":
		m := map[string]string{"veryfast": "10", "faster": "9", "fast": "8", "medium": "6", "slow": "4", "slower": "3"}
		return []string{"-preset", m[preset]}
	case strings.HasSuffix(enc, "_nvenc"):
		m := map[string]string{"veryfast": "p2", "faster": "p3", "fast": "p4", "medium": "p5", "slow": "p6", "slower": "p7"}
		return []string{"-preset", m[preset]}
	}
	return nil
}

// BuildArgs constructs the ffmpeg command line. Exposed for tests.
func BuildArgs(in, out string, info *probe.Info, cfg plugin.Config, accel string) []string {
	codec := cfg.String("target_codec")
	enc := encoderFor(codec, accel)
	dev := cfg.String("hw_device")
	q := strconv.Itoa(cfg.Int("quality"))
	maxH, _ := strconv.Atoi(cfg.String("max_height"))
	scale := info != nil && maxH > 0 && info.Height > maxH
	container := cfg.String("container")

	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "warning", "-nostats", "-progress", "pipe:1"}
	var vf []string
	switch accel {
	case "vaapi":
		args = append(args, "-vaapi_device", dev, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi")
		// format=nv12|vaapi,hwupload works whether or not decode stayed on the GPU.
		vf = append(vf, "format=nv12|vaapi", "hwupload")
		if scale {
			vf = append(vf, fmt.Sprintf("scale_vaapi=w=-2:h=%d", maxH))
		}
	case "qsv":
		args = append(args, "-hwaccel", "qsv", "-qsv_device", dev, "-hwaccel_output_format", "qsv")
		if scale {
			vf = append(vf, fmt.Sprintf("scale_qsv=w=-1:h=%d", maxH))
		}
	case "nvenc":
		args = append(args, "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
		if scale {
			vf = append(vf, fmt.Sprintf("scale_cuda=-2:%d", maxH))
		}
	default:
		if scale {
			vf = append(vf, fmt.Sprintf("scale=-2:%d", maxH))
		}
	}
	args = append(args, "-i", in, "-map", "0:v:0", "-map", "0:a?")

	// Subtitles
	subCodec := ""
	if cfg.String("subtitles") == "copy" && info != nil {
		subIdx := 0
		for _, s := range info.Streams {
			if s.CodecType != "subtitle" {
				continue
			}
			if container == "mp4" {
				if textSubs[s.CodecName] {
					args = append(args, "-map", fmt.Sprintf("0:s:%d", subIdx))
					subCodec = "mov_text"
				}
			} else {
				args = append(args, "-map", fmt.Sprintf("0:s:%d", subIdx))
				subCodec = "copy"
			}
			subIdx++
		}
	}
	if container == "mkv" {
		args = append(args, "-map", "0:t?") // fonts and other attachments
	}
	args = append(args, "-map_metadata", "0", "-map_chapters", "0")
	if len(vf) > 0 {
		args = append(args, "-vf", strings.Join(vf, ","))
	}
	args = append(args, "-c:v", enc)
	switch {
	case strings.HasSuffix(enc, "_vaapi"):
		args = append(args, "-rc_mode", "CQP", "-qp", q)
	case strings.HasSuffix(enc, "_qsv"):
		args = append(args, "-global_quality", q)
	case strings.HasSuffix(enc, "_nvenc"):
		args = append(args, "-rc", "vbr", "-cq", q, "-b:v", "0")
	default:
		args = append(args, "-crf", q)
	}
	args = append(args, presetFor(enc, cfg.String("preset"))...)
	if codec == "hevc" && container == "mp4" {
		args = append(args, "-tag:v", "hvc1")
	}
	switch cfg.String("audio_codec") {
	case "aac":
		args = append(args, "-c:a", "aac", "-b:a", cfg.String("audio_bitrate"))
	case "opus":
		args = append(args, "-c:a", "libopus", "-b:a", cfg.String("audio_bitrate"))
	default:
		args = append(args, "-c:a", "copy")
	}
	if subCodec != "" {
		args = append(args, "-c:s", subCodec)
	}
	if container == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	if extra := strings.Fields(cfg.String("extra_args")); len(extra) > 0 {
		args = append(args, extra...)
	}
	return append(args, out)
}

// Execute implements plugin.Executor.
func (p *Plugin) Execute(ctx context.Context, t *plugin.Task, r plugin.Reporter) (*plugin.Result, error) {
	cfg := t.Config
	info := t.Probe
	if info == nil {
		r.Stage("probing")
		var err error
		if info, _, err = probe.File(ctx, t.InputPath); err != nil {
			return nil, &plugin.Error{Reason: err.Error()}
		}
	}
	if !info.HasVideo() {
		return nil, &plugin.Error{Reason: "input has no video stream"}
	}
	if cfg.Bool("skip_if_target") && sameCodec(info.Codec, cfg.String("target_codec")) && !needsScale(info.Height, cfg) {
		return &plugin.Result{Skipped: true, Note: "already " + info.Codec + ", nothing to do"}, nil
	}
	accel, warn, err := resolveAccel(cfg, t.Hardware)
	if err != nil {
		return nil, &plugin.Error{Reason: err.Error()}
	}
	if warn != "" {
		r.Log("warn", warn)
	}

	ext := "." + cfg.String("container")
	base := strings.TrimSuffix(filepath.Base(t.InputPath), filepath.Ext(t.InputPath))
	out := filepath.Join(t.WorkDir, base+ext)
	if filepath.Clean(out) == filepath.Clean(t.InputPath) {
		out = filepath.Join(t.WorkDir, base+".kf"+ext)
	}
	for _, a := range strings.Fields(cfg.String("extra_args")) {
		if strings.HasPrefix(a, "-") && strings.Contains(a, "=") && !strings.Contains(a, ":") {
			r.Log("warn", fmt.Sprintf("extra argument %q looks like -option=value; FFmpeg expects the option and value separated by a space (e.g. %s %s)", a, a[:strings.Index(a, "=")], a[strings.Index(a, "=")+1:]))
		}
	}
	args := BuildArgs(t.InputPath, out, info, cfg, accel)
	r.Log("info", "ffmpeg "+quoteArgs(args))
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
	speed := parseProgress(stdout, info.Duration, r)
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
		return nil, &plugin.Error{
			Reason:  fmt.Sprintf("ffmpeg exited with code %d: %s", code, stderr.ErrorLines(3)),
			LogTail: stderr.String(),
		}
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		r.Log("warn", "ffmpeg warnings: "+truncate(s, 2000))
	}

	// Verify the output before declaring success.
	r.Stage("verifying")
	outInfo, _, err := probe.File(ctx, out)
	if err != nil {
		return nil, &plugin.Error{Reason: "output verification failed: " + err.Error(), LogTail: stderr.String()}
	}
	if !outInfo.HasVideo() {
		return nil, &plugin.Error{Reason: "output verification failed: no video stream in output", LogTail: stderr.String()}
	}
	if info.Duration > 0 && outInfo.Duration > 0 {
		if diff := math.Abs(info.Duration - outInfo.Duration); diff > math.Max(2, info.Duration*0.02) {
			return nil, &plugin.Error{Reason: fmt.Sprintf("output verification failed: duration %.1fs differs from source %.1fs", outInfo.Duration, info.Duration), LogTail: stderr.String()}
		}
	}
	note := fmt.Sprintf("%s → %s %dx%d (%s) in %s", info.Codec, outInfo.Codec, outInfo.Width, outInfo.Height, encoderFor(cfg.String("target_codec"), accel), time.Since(start).Round(time.Second))
	if speed != "" {
		note += ", " + speed
	}
	return &plugin.Result{OutputPath: out, OutputName: base + ext, Note: note}, nil
}

// parseProgress consumes `-progress pipe:1` output and reports a fraction.
func parseProgress(rd io.Reader, duration float64, r plugin.Reporter) string {
	sc := bufio.NewScanner(rd)
	speed := ""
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
		case "speed":
			if v = strings.TrimSpace(v); v != "N/A" {
				speed = v
			}
		case "progress":
			if v == "end" {
				r.Progress(1)
			}
		}
	}
	return speed
}

func quoteArgs(a []string) string {
	out := make([]string, len(a))
	for i, s := range a {
		if strings.ContainsAny(s, " '\"|") {
			out[i] = strconv.Quote(s)
		} else {
			out[i] = s
		}
	}
	return strings.Join(out, " ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
