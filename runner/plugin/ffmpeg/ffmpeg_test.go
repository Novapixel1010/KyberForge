package ffmpeg

import (
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
)

func cfg(over map[string]any) plugin.Config {
	return plugin.Resolve(New().Manifest(), over)
}

func TestBuildArgsSoftware(t *testing.T) {
	info := &probe.Info{Width: 3840, Height: 2160, Codec: "h264", Streams: []probe.Stream{{CodecType: "video"}, {CodecType: "subtitle", CodecName: "hdmv_pgs_subtitle"}, {CodecType: "subtitle", CodecName: "subrip"}}}
	a := strings.Join(BuildArgs("in.mkv", "out.mp4", info, cfg(map[string]any{"target_codec": "hevc", "container": "mp4", "max_height": "1080"}), "none"), " ")
	for _, want := range []string{"-c:v libx265", "-crf 23", "-preset medium", "scale=-2:1080", "-tag:v hvc1", "-map 0:s:1", "-c:s mov_text", "+faststart"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	if strings.Contains(a, "-map 0:s:0") {
		t.Errorf("PGS subtitle must not be mapped into mp4: %s", a)
	}
}

func TestBuildArgsHardware(t *testing.T) {
	info := &probe.Info{Width: 1920, Height: 1080, Codec: "h264"}
	va := strings.Join(BuildArgs("i", "o.mkv", info, cfg(map[string]any{"target_codec": "hevc", "hw_accel": "vaapi"}), "vaapi"), " ")
	if !strings.Contains(va, "-c:v hevc_vaapi") || !strings.Contains(va, "format=nv12|vaapi,hwupload") || !strings.Contains(va, "-qp 23") {
		t.Errorf("vaapi args wrong: %s", va)
	}
	nv := strings.Join(BuildArgs("i", "o.mkv", info, cfg(map[string]any{"hw_accel": "nvenc", "target_codec": "av1", "preset": "slow"}), "nvenc"), " ")
	if !strings.Contains(nv, "-hwaccel cuda") || !strings.Contains(nv, "-c:v av1_nvenc") || !strings.Contains(nv, "-preset p6") {
		t.Errorf("nvenc args wrong: %s", nv)
	}
}

func TestAccepts(t *testing.T) {
	p := New()
	c := cfg(nil)
	if ok, _ := p.Accepts(plugin.Candidate{Ext: ".mkv", Probe: &probe.Info{Width: 1920, Height: 1080, Codec: "h264"}}, c); !ok {
		t.Error("h264 mkv should be accepted")
	}
	if ok, why := p.Accepts(plugin.Candidate{Ext: ".mkv", Probe: &probe.Info{Width: 1920, Height: 1080, Codec: "av1"}}, c); ok || why == "" {
		t.Error("av1 should be skipped with a reason (default target is AV1)")
	}
	if ok, _ := p.Accepts(plugin.Candidate{Ext: ".txt"}, c); ok {
		t.Error("txt should be rejected")
	}
}

func TestResolveFallbackWhenNoGPU(t *testing.T) {
	c := cfg(map[string]any{"hw_accel": "nvenc", "hw_fallback": true})
	accel, warn, err := resolveAccel(c, plugin.Hardware{})
	if err != nil || accel != "none" || warn == "" {
		t.Fatalf("expected software fallback with warning, got %q %q %v", accel, warn, err)
	}
	c["hw_fallback"] = false
	if _, _, err := resolveAccel(c, plugin.Hardware{}); err == nil {
		t.Fatal("expected explicit error without fallback")
	}
}

func TestDefaultCPUEncoderNote(t *testing.T) {
	m := New().Manifest()
	var note *plugin.FieldNote
	var def any
	for _, f := range m.Fields {
		if f.Key == "hw_accel" {
			note = f.Note
		}
		if f.Key == "target_codec" {
			def = f.Default
		}
	}
	if note == nil || note.From != "target_codec" || note.ShowIf["hw_accel"][0] != "none" {
		t.Fatalf("hw_accel must carry a CPU encoder note: %+v", note)
	}
	if got := note.Map[def.(string)]; got != "libsvtav1" {
		t.Fatalf("default CPU encoder shown as %q, want libsvtav1", got)
	}
	for codec, enc := range note.Map {
		if enc != encoderFor(codec, "none") {
			t.Errorf("note for %s says %s but encoder is %s", codec, enc, encoderFor(codec, "none"))
		}
	}
	a := strings.Join(BuildArgs("i", "o.mkv", &probe.Info{Width: 1920, Height: 1080, Codec: "h264"}, cfg(map[string]any{"extra_args": "-pix_fmt yuv420p10le -preset 6"}), "none"), " ")
	if !strings.Contains(a, "-c:v libsvtav1") || !strings.Contains(a, "-pix_fmt yuv420p10le -preset 6 o.mkv") {
		t.Fatalf("default build or extra args placement wrong: %s", a)
	}
}

func TestAudioAC3AndAACEncoder(t *testing.T) {
	info := &probe.Info{Width: 1920, Height: 1080, Codec: "h264", Streams: []probe.Stream{
		{CodecType: "video"}, {CodecType: "audio", Channels: 8}, {CodecType: "audio", Channels: 2}}}
	a := strings.Join(BuildArgs("i", "o.mkv", info, cfg(map[string]any{"audio_codec": "ac3", "audio_bitrate": "640k"}), "none"), " ")
	if !strings.Contains(a, "-c:a ac3 -b:a 640k") || !strings.Contains(a, "-ac:a:0 6") || strings.Contains(a, "-ac:a:1") {
		t.Errorf("ac3 args wrong (only the 7.1 track should be downmixed): %s", a)
	}
	fdk := strings.Join(BuildArgs("i", "o.mkv", info, withKey(cfg(map[string]any{"audio_codec": "aac"}), "aac_encoder", "libfdk_aac"), "none"), " ")
	if !strings.Contains(fdk, "-c:a libfdk_aac") {
		t.Errorf("aac should use the resolved encoder: %s", fdk)
	}
	def := strings.Join(BuildArgs("i", "o.mkv", info, cfg(map[string]any{"audio_codec": "aac"}), "none"), " ")
	if !strings.Contains(def, "-c:a aac") {
		t.Errorf("aac without a resolved encoder should use native aac: %s", def)
	}
}
