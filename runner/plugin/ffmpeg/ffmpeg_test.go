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
	a := strings.Join(BuildArgs("in.mkv", "out.mp4", info, cfg(map[string]any{"container": "mp4", "max_height": "1080"}), "none"), " ")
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
	va := strings.Join(BuildArgs("i", "o.mkv", info, cfg(map[string]any{"hw_accel": "vaapi"}), "vaapi"), " ")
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
	if ok, why := p.Accepts(plugin.Candidate{Ext: ".mkv", Probe: &probe.Info{Width: 1920, Height: 1080, Codec: "hevc"}}, c); ok || why == "" {
		t.Error("hevc should be skipped with a reason")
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
