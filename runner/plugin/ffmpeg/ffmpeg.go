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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/ffenc"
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

var secShow = map[string][]string{"secondary_enabled": {"true"}}

// secondaryBoxes maps the target-size option to a bounding box.
var secondaryBoxes = map[string][2]int{"1440": {2560, 1440}, "1080": {1920, 1080}, "720": {1280, 720}, "480": {854, 480}}

var suffixRe = regexp.MustCompile(`^[A-Za-z0-9 ._()\[\]-]{1,40}$`)

// ValidateConfig implements plugin.ConfigValidator (checked when saving).
func (p *Plugin) ValidateConfig(cfg plugin.Config) error {
	if !cfg.Bool("secondary_enabled") {
		return nil
	}
	suf := cfg.String("secondary_suffix")
	if strings.TrimSpace(strings.Trim(suf, ".")) == "" {
		return errors.New("Secondary output: the file-name suffix can't be empty — it keeps the secondary file from overwriting the main one")
	}
	if !suffixRe.MatchString(suf) {
		return fmt.Errorf("Secondary output: suffix %q may only contain letters, digits, space and . _ - ( ) [ ] (max 40), no slashes", suf)
	}
	return nil
}

// FitBox scales w×h down to fit inside maxW×maxH, keeping the aspect ratio and
// returning even dimensions (required by most encoders). It never upscales:
// scaled is false when the source already fits.
func FitBox(w, h, maxW, maxH int) (nw, nh int, scaled bool) {
	if w <= 0 || h <= 0 || maxW <= 0 || maxH <= 0 || (w <= maxW && h <= maxH) {
		return w, h, false
	}
	f := math.Min(float64(maxW)/float64(w), float64(maxH)/float64(h))
	even := func(v float64, limit int) int {
		n := int(math.Round(v))
		if n > limit {
			n = limit
		}
		n -= n % 2
		if n < 2 {
			n = 2
		}
		return n
	}
	return even(float64(w)*f, maxW), even(float64(h)*f, maxH), true
}

// withKey returns a copy of cfg with k set (the stored config is not changed).
func withKey(cfg plugin.Config, k string, v any) plugin.Config {
	c := plugin.Config{}
	for kk, vv := range cfg {
		c[kk] = vv
	}
	c[k] = v
	return c
}

// secondaryConfig derives the encode settings of the secondary copy from the
// main config: codec/container/quality/audio overrides, no main extra args.
func secondaryConfig(cfg plugin.Config) plugin.Config {
	sc := plugin.Config{}
	for k, v := range cfg {
		sc[k] = v
	}
	if c := cfg.String("secondary_codec"); c != "same" {
		sc["target_codec"] = c
	}
	if c := cfg.String("secondary_container"); c != "same" {
		sc["container"] = c
	}
	sc["quality"] = cfg.Int("secondary_quality")
	sc["max_height"] = "none"
	sc["extra_args"] = cfg.String("secondary_extra_args")
	if cfg.String("secondary_audio") == "aac" {
		sc["audio_codec"] = "aac"
		sc["audio_bitrate"] = "160k"
		sc["audio_channels"] = 2
	}
	return sc
}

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
				Options: []plugin.Option{{Value: "copy", Label: "Copy (passthrough)"}, {Value: "aac", Label: "AAC"}, {Value: "ac3", Label: "AC3 (Dolby Digital)"}, {Value: "opus", Label: "Opus"}},
				Note: &plugin.FieldNote{Label: "Encoder", From: "audio_codec", Map: map[string]string{"aac": "libfdk_aac (falls back to aac if FFmpeg lacks it)", "ac3": "ac3", "opus": "libopus"},
					ShowIf: map[string][]string{"audio_codec": {"aac", "ac3", "opus"}}}},
			{Key: "audio_bitrate", Label: "Audio bitrate", Type: plugin.FieldString, Default: "192k", Group: "Audio & subtitles",
				Help:   "Per track, e.g. 192k for stereo AAC/Opus, 448k–640k for 5.1 AC3 (AC3 maximum 640k).",
				ShowIf: map[string][]string{"audio_codec": {"aac", "ac3", "opus"}}},
			{Key: "subtitles", Label: "Subtitles", Type: plugin.FieldSelect, Default: "copy", Group: "Audio & subtitles",
				Help:    "MP4 only supports text subtitles; image-based tracks (PGS/VobSub) are dropped for MP4 output.",
				Options: []plugin.Option{{Value: "copy", Label: "Keep"}, {Value: "drop", Label: "Remove"}}},
			{Key: "container", Label: "Output container", Type: plugin.FieldSelect, Default: "mkv", Group: "Output",
				Options: []plugin.Option{{Value: "mkv", Label: "Matroska (.mkv)"}, {Value: "mp4", Label: "MPEG-4 (.mp4)"}}},
			{Key: "extensions", Label: "File extensions", Type: plugin.FieldString, Default: ".mkv,.mp4,.m4v,.avi,.mov,.wmv,.ts,.m2ts,.webm,.flv,.mpg,.mpeg", Group: "Output",
				Help: "Comma-separated list of extensions this plugin will pick up from the library."},
			{Key: "extra_args", Label: "Extra output arguments", Type: plugin.FieldString, Default: "", Group: "Output", Placeholder: "-pix_fmt yuv420p10le -preset 6",
				Help: "Advanced. These arguments are appended before the output path. Separate each argument and its value with a space, e.g. -pix_fmt yuv420p10le -preset 6 (not -pix_fmt=yuv420p10le)."},

			// Secondary output (off by default; existing configs are unaffected).
			{Key: "secondary_enabled", Label: "Also create a secondary, more compatible copy", Type: plugin.FieldBool, Default: false, Group: "Secondary output",
				Help: "For older TVs, phones and low-bandwidth streaming. Encoded from the original source after the main file; both files are written to the destination folder. If either encode fails, neither is delivered."},
			{Key: "secondary_suffix", Label: "File-name suffix", Type: plugin.FieldString, Default: ".compat", Group: "Secondary output", ShowIf: secShow,
				Placeholder: ".compat",
				Help:        "Added before the extension: Movie.mkv → Movie.compat.mp4 next to it. Letters, digits, space and . _ - ( ) [ ] only; must make the name differ from the main file."},
			{Key: "secondary_codec", Label: "Video codec", Type: plugin.FieldSelect, Default: "h264", Group: "Secondary output", ShowIf: secShow,
				Help:    "H.264 plays almost everywhere.",
				Options: []plugin.Option{{Value: "h264", Label: "H.264 / AVC (most compatible)"}, {Value: "hevc", Label: "HEVC / H.265"}, {Value: "av1", Label: "AV1"}, {Value: "same", Label: "Same as main output"}}},
			{Key: "secondary_container", Label: "Container", Type: plugin.FieldSelect, Default: "mp4", Group: "Secondary output", ShowIf: secShow,
				Options: []plugin.Option{{Value: "mp4", Label: "MPEG-4 (.mp4, most compatible)"}, {Value: "mkv", Label: "Matroska (.mkv)"}, {Value: "same", Label: "Same as main output"}}},
			{Key: "secondary_quality", Label: "Quality (CRF / QP / CQ)", Type: plugin.FieldInt, Default: 23, Min: plugin.IntPtr(0), Max: plugin.IntPtr(63), Group: "Secondary output", ShowIf: secShow},
			{Key: "secondary_audio", Label: "Audio", Type: plugin.FieldSelect, Default: "aac", Group: "Secondary output", ShowIf: secShow,
				Help:    "Stereo AAC avoids codecs many players and the MP4 container can't handle (TrueHD, DTS).",
				Options: []plugin.Option{{Value: "aac", Label: "AAC stereo 160k (most compatible)"}, {Value: "same", Label: "Same as main output"}}},
			{Key: "secondary_downscale", Label: "Downscale the secondary copy", Type: plugin.FieldBool, Default: false, Group: "Secondary output", ShowIf: secShow,
				Help: "Fits the video inside the target size, keeps the aspect ratio and even dimensions, and never upscales smaller sources."},
			{Key: "secondary_max", Label: "Target size", Type: plugin.FieldSelect, Default: "720", Group: "Secondary output",
				ShowIf:  map[string][]string{"secondary_enabled": {"true"}, "secondary_downscale": {"true"}},
				Options: []plugin.Option{{Value: "1440", Label: "1440p (2560×1440)"}, {Value: "1080", Label: "1080p (1920×1080)"}, {Value: "720", Label: "720p (1280×720)"}, {Value: "480", Label: "480p (854×480)"}}},
			{Key: "secondary_extra_args", Label: "Extra output arguments (secondary)", Type: plugin.FieldString, Default: "", Group: "Secondary output", ShowIf: secShow,
				Placeholder: "-profile:v high -level 4.1",
				Help:        "Advanced. Appended before the secondary output path; each argument and its value separated by a space. The main output's extra arguments are not applied here."},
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

// BuildArgs constructs the ffmpeg command line for the main output. Exposed for tests.
func BuildArgs(in, out string, info *probe.Info, cfg plugin.Config, accel string) []string {
	return buildArgs(in, out, info, cfg, accel, 0, 0)
}

// BuildScaledArgs is BuildArgs with an exact output size (secondary copy).
func BuildScaledArgs(in, out string, info *probe.Info, cfg plugin.Config, accel string, w, h int) []string {
	return buildArgs(in, out, info, cfg, accel, w, h)
}

func buildArgs(in, out string, info *probe.Info, cfg plugin.Config, accel string, sw, sh int) []string {
	codec := cfg.String("target_codec")
	enc := encoderFor(codec, accel)
	dev := cfg.String("hw_device")
	q := strconv.Itoa(cfg.Int("quality"))
	maxH, _ := strconv.Atoi(cfg.String("max_height"))
	scale := info != nil && maxH > 0 && info.Height > maxH
	exact := sw > 0 && sh > 0
	container := cfg.String("container")

	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "warning", "-nostats", "-progress", "pipe:1"}
	var vf []string
	switch accel {
	case "vaapi":
		args = append(args, "-vaapi_device", dev, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi")
		// format=nv12|vaapi,hwupload works whether or not decode stayed on the GPU.
		vf = append(vf, "format=nv12|vaapi", "hwupload")
		if exact {
			vf = append(vf, fmt.Sprintf("scale_vaapi=w=%d:h=%d", sw, sh))
		} else if scale {
			vf = append(vf, fmt.Sprintf("scale_vaapi=w=-2:h=%d", maxH))
		}
	case "qsv":
		args = append(args, "-hwaccel", "qsv", "-qsv_device", dev, "-hwaccel_output_format", "qsv")
		if exact {
			vf = append(vf, fmt.Sprintf("scale_qsv=w=%d:h=%d", sw, sh))
		} else if scale {
			vf = append(vf, fmt.Sprintf("scale_qsv=w=-1:h=%d", maxH))
		}
	case "nvenc":
		args = append(args, "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
		if exact {
			vf = append(vf, fmt.Sprintf("scale_cuda=%d:%d", sw, sh))
		} else if scale {
			vf = append(vf, fmt.Sprintf("scale_cuda=-2:%d", maxH))
		}
	default:
		if exact {
			vf = append(vf, fmt.Sprintf("scale=%d:%d", sw, sh))
		} else if scale {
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
		enc := cfg.String("aac_encoder") // resolved per node in Execute (libfdk_aac or aac)
		if enc == "" {
			enc = "aac"
		}
		args = append(args, "-c:a", enc, "-b:a", cfg.String("audio_bitrate"))
		if ch := cfg.Int("audio_channels"); ch > 0 {
			args = append(args, "-ac", strconv.Itoa(ch))
		}
	case "ac3":
		args = append(args, "-c:a", "ac3", "-b:a", cfg.String("audio_bitrate"))
		// AC3 carries at most 5.1: downmix only tracks with more channels.
		if info != nil {
			n := 0
			for _, st := range info.Streams {
				if st.CodecType != "audio" {
					continue
				}
				if st.Channels > 6 {
					args = append(args, fmt.Sprintf("-ac:a:%d", n), "6")
				}
				n++
			}
		}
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
	if cfg.String("audio_codec") == "aac" || (cfg.Bool("secondary_enabled") && cfg.String("secondary_audio") == "aac") {
		enc, fallback := ffenc.AAC(Binary)
		if fallback {
			r.Log("warn", ffenc.FallbackNote)
		}
		cfg = withKey(cfg, "aac_encoder", enc)
	}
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
	secondary := cfg.Bool("secondary_enabled")
	if secondary {
		if err := p.ValidateConfig(cfg); err != nil {
			return nil, &plugin.Error{Reason: err.Error()}
		}
	}
	pr := r
	if secondary {
		pr = &scaledReporter{Reporter: r, lo: 0, hi: 0.6}
	}
	args := BuildArgs(t.InputPath, out, info, cfg, accel)
	r.Log("info", "main output: ffmpeg "+quoteArgs(args))
	r.Stage("encoding")
	r.Progress(0)
	start := time.Now()
	outInfo, speed, err := runEncode(ctx, args, out, info, pr)
	if err != nil {
		return nil, err
	}
	note := fmt.Sprintf("%s → %s %dx%d (%s) in %s", info.Codec, outInfo.Codec, outInfo.Width, outInfo.Height, encoderFor(cfg.String("target_codec"), accel), time.Since(start).Round(time.Second))
	if speed != "" {
		note += ", " + speed
	}
	res := &plugin.Result{OutputPath: out, OutputName: base + ext, Note: note, Width: outInfo.Width, Height: outInfo.Height, Codec: outInfo.Codec}
	if !secondary {
		return res, nil
	}

	// Secondary copy: encoded from the original source (never from the main
	// output) so quality loss doesn't compound.
	sc := secondaryConfig(cfg)
	sext := "." + sc.String("container")
	sname := base + cfg.String("secondary_suffix") + sext
	if strings.EqualFold(sname, base+ext) || strings.EqualFold(sname, filepath.Base(t.InputPath)) {
		return nil, &plugin.Error{Reason: fmt.Sprintf("secondary output name %q would collide with the main output or the source; change the suffix", sname)}
	}
	sout := filepath.Join(t.WorkDir, "secondary", sname)
	if err := os.MkdirAll(filepath.Dir(sout), 0o755); err != nil {
		return nil, err
	}
	saccel, swarn, err := resolveAccel(sc, t.Hardware)
	if err != nil {
		return nil, &plugin.Error{Reason: "secondary output: " + err.Error()}
	}
	if swarn != "" {
		r.Log("warn", "secondary output: "+swarn)
	}
	sw, sh, downscaled := 0, 0, false
	if cfg.Bool("secondary_downscale") {
		box, ok := secondaryBoxes[cfg.String("secondary_max")]
		if !ok {
			box = secondaryBoxes["720"]
		}
		w, h := displaySize(info)
		if nw, nh, scaled := FitBox(w, h, box[0], box[1]); scaled {
			sw, sh, downscaled = nw, nh, true
			r.Log("info", fmt.Sprintf("secondary output: downscaling %dx%d → %dx%d (fits %dx%d)", w, h, nw, nh, box[0], box[1]))
		} else {
			r.Log("info", fmt.Sprintf("secondary output: source %dx%d already fits %dx%d, not upscaling", w, h, box[0], box[1]))
		}
	}
	sargs := BuildScaledArgs(t.InputPath, sout, info, sc, saccel, sw, sh)
	r.Log("info", "secondary output: ffmpeg "+quoteArgs(sargs))
	r.Stage("secondary")
	sstart := time.Now()
	sInfo, _, err := runEncode(ctx, sargs, sout, info, &scaledReporter{Reporter: r, lo: 0.6, hi: 1})
	if err != nil {
		os.Remove(sout)
		var pe *plugin.Error
		if errors.As(err, &pe) {
			pe.Reason = "secondary output failed (main output discarded): " + pe.Reason
		}
		return nil, err
	}
	snote := fmt.Sprintf("%s %dx%d (%s) in %s", sInfo.Codec, sInfo.Width, sInfo.Height, encoderFor(sc.String("target_codec"), saccel), time.Since(sstart).Round(time.Second))
	if downscaled {
		snote += ", downscaled"
	}
	r.Log("info", "secondary output ready: "+sname+" — "+snote)
	res.Extra = append(res.Extra, plugin.Output{
		Role: "secondary", Path: sout, Name: sname, Note: snote,
		Width: sInfo.Width, Height: sInfo.Height, Codec: sInfo.Codec, Downscaled: downscaled,
	})
	return res, nil
}

// displaySize is the coded size of the source video, rotated when the stream
// carries a 90/270° rotation so portrait phone videos fit the box correctly.
func displaySize(info *probe.Info) (int, int) { return info.DisplaySize() }

// scaledReporter maps 0..1 progress of one encode into [lo, hi] of the job.
type scaledReporter struct {
	plugin.Reporter
	lo, hi float64
}

func (s *scaledReporter) Progress(f float64) { s.Reporter.Progress(s.lo + f*(s.hi-s.lo)) }

// runEncode runs one ffmpeg invocation and verifies its output.
func runEncode(ctx context.Context, args []string, out string, info *probe.Info, r plugin.Reporter) (*probe.Info, string, error) {
	cmd := exec.CommandContext(ctx, Binary, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	stderr := proc.NewTail(32 * 1024)
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", &plugin.Error{Reason: fmt.Sprintf("could not start ffmpeg: %v", err)}
	}
	speed := parseProgress(stdout, info.Duration, r)
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return nil, "", &plugin.Error{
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
		return nil, "", &plugin.Error{Reason: "output verification failed: " + err.Error(), LogTail: stderr.String()}
	}
	if !outInfo.HasVideo() {
		return nil, "", &plugin.Error{Reason: "output verification failed: no video stream in output", LogTail: stderr.String()}
	}
	if info.Duration > 0 && outInfo.Duration > 0 {
		if diff := math.Abs(info.Duration - outInfo.Duration); diff > math.Max(2, info.Duration*0.02) {
			return nil, "", &plugin.Error{Reason: fmt.Sprintf("output verification failed: duration %.1fs differs from source %.1fs", outInfo.Duration, info.Duration), LogTail: stderr.String()}
		}
	}
	return outInfo, speed, nil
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
