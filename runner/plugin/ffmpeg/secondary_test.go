package ffmpeg

import (
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
)

// Golden command lines captured from the code before secondary outputs
// existed: configs saved without the new keys must encode identically.
func TestBuildArgsBackwardCompatible(t *testing.T) {
	info := &probe.Info{Width: 3840, Height: 2160, Codec: "h264", Duration: 60, Streams: []probe.Stream{{CodecType: "video"}, {CodecType: "audio"}, {CodecType: "subtitle", CodecName: "subrip"}}}
	cases := []struct {
		over  map[string]any
		accel string
		want  string
	}{
		{map[string]any{}, "none",
			"-hide_banner -nostdin -y -loglevel warning -nostats -progress pipe:1 -i in.mkv -map 0:v:0 -map 0:a? -map 0:s:0 -map 0:t? -map_metadata 0 -map_chapters 0 -c:v libsvtav1 -crf 23 -preset 6 -c:a copy -c:s copy out"},
		{map[string]any{"target_codec": "hevc", "container": "mp4", "max_height": "1080", "audio_codec": "aac"}, "none",
			"-hide_banner -nostdin -y -loglevel warning -nostats -progress pipe:1 -i in.mkv -map 0:v:0 -map 0:a? -map 0:s:0 -map_metadata 0 -map_chapters 0 -vf scale=-2:1080 -c:v libx265 -crf 23 -preset medium -tag:v hvc1 -c:a aac -b:a 192k -c:s mov_text -movflags +faststart out"},
		{map[string]any{"target_codec": "hevc", "hw_accel": "vaapi", "max_height": "1080"}, "vaapi",
			"-hide_banner -nostdin -y -loglevel warning -nostats -progress pipe:1 -vaapi_device /dev/dri/renderD128 -hwaccel vaapi -hwaccel_output_format vaapi -i in.mkv -map 0:v:0 -map 0:a? -map 0:s:0 -map 0:t? -map_metadata 0 -map_chapters 0 -vf format=nv12|vaapi,hwupload,scale_vaapi=w=-2:h=1080 -c:v hevc_vaapi -rc_mode CQP -qp 23 -c:a copy -c:s copy out"},
		{map[string]any{"target_codec": "av1", "hw_accel": "nvenc", "max_height": "720"}, "nvenc",
			"-hide_banner -nostdin -y -loglevel warning -nostats -progress pipe:1 -hwaccel cuda -hwaccel_output_format cuda -i in.mkv -map 0:v:0 -map 0:a? -map 0:s:0 -map 0:t? -map_metadata 0 -map_chapters 0 -vf scale_cuda=-2:720 -c:v av1_nvenc -rc vbr -cq 23 -b:v 0 -preset p5 -c:a copy -c:s copy out"},
	}
	for i, c := range cases {
		if got := strings.Join(BuildArgs("in.mkv", "out", info, cfg(c.over), c.accel), " "); got != c.want {
			t.Errorf("case %d changed:\n got %s\nwant %s", i, got, c.want)
		}
	}
	// Old saved configs don't have the new keys: the feature resolves to off.
	if c := cfg(map[string]any{"target_codec": "hevc"}); c.Bool("secondary_enabled") || c.Bool("secondary_downscale") {
		t.Fatal("secondary output must default to disabled")
	}
}

func TestFitBox(t *testing.T) {
	cases := []struct {
		name         string
		w, h, bw, bh int
		ww, wh       int
		scaled       bool
	}{
		{"4K to 720p", 3840, 2160, 1280, 720, 1280, 720, true},
		{"1080p to 480p box (854 wide)", 1920, 1080, 854, 480, 852, 480, true},
		{"scope 2.39:1", 3840, 1608, 1280, 720, 1280, 536, true},
		{"4:3", 1440, 1080, 1280, 720, 960, 720, true},
		{"portrait phone", 1080, 1920, 1280, 720, 404, 720, true},
		{"odd source", 1919, 1079, 1280, 720, 1280, 720, true},
		{"odd result rounds even", 1000, 999, 500, 500, 500, 500, true},
		{"already smaller: never upscale", 960, 540, 1280, 720, 960, 540, false},
		{"exactly the box", 1280, 720, 1280, 720, 1280, 720, false},
		{"extreme aspect keeps >=2", 10000, 2, 1280, 720, 1280, 2, true},
		{"unknown size", 0, 0, 1280, 720, 0, 0, false},
	}
	for _, c := range cases {
		w, h, s := FitBox(c.w, c.h, c.bw, c.bh)
		if w != c.ww || h != c.wh || s != c.scaled {
			t.Errorf("%s: FitBox(%d,%d,%d,%d) = %d,%d,%v want %d,%d,%v", c.name, c.w, c.h, c.bw, c.bh, w, h, s, c.ww, c.wh, c.scaled)
		}
		if s && (w%2 != 0 || h%2 != 0 || w > c.bw || h > c.bh) {
			t.Errorf("%s: %dx%d not even or outside the box", c.name, w, h)
		}
	}
}

func TestDisplaySizeRotation(t *testing.T) {
	info, err := probe.Parse([]byte(`{"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"side_data_list":[{"rotation":-90}]}],"format":{"duration":"5"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if w, h := info.DisplaySize(); info.Rotation != 270 || w != 1080 || h != 1920 {
		t.Fatalf("rotation %d display %dx%d", info.Rotation, w, h)
	}
}

func TestSecondaryArgs(t *testing.T) {
	info := &probe.Info{Width: 3840, Height: 2160, Codec: "hevc", Streams: []probe.Stream{{CodecType: "video"}, {CodecType: "audio"}, {CodecType: "subtitle", CodecName: "subrip"}}}
	main := cfg(map[string]any{"target_codec": "av1", "container": "mkv", "max_height": "1080", "extra_args": "-pix_fmt yuv420p10le",
		"secondary_enabled": true, "secondary_quality": 26})
	sc := secondaryConfig(main)

	// Enabled without downscale: original resolution, main scaling and main extra args not applied.
	a := strings.Join(BuildScaledArgs("in.mkv", "s.mp4", info, sc, "none", 0, 0), " ")
	for _, want := range []string{"-c:v libx264", "-crf 26", "-c:a aac -b:a 160k -ac 2", "-c:s mov_text", "+faststart", "-map_metadata 0", "-map_chapters 0"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	for _, bad := range []string{"scale=", "yuv420p10le"} {
		if strings.Contains(a, bad) {
			t.Errorf("unexpected %q in %s", bad, a)
		}
	}
	// Enabled with downscale: exact even size.
	if a := strings.Join(BuildScaledArgs("in.mkv", "s.mp4", info, sc, "none", 1280, 720), " "); !strings.Contains(a, "-vf scale=1280:720") {
		t.Errorf("expected exact scale: %s", a)
	}
	if a := strings.Join(BuildScaledArgs("in.mkv", "s.mp4", info, sc, "vaapi", 1280, 720), " "); !strings.Contains(a, "scale_vaapi=w=1280:h=720") {
		t.Errorf("expected vaapi exact scale: %s", a)
	}
	// "same" keeps main codec/container/audio.
	same := secondaryConfig(cfg(map[string]any{"target_codec": "hevc", "container": "mkv", "secondary_enabled": true,
		"secondary_codec": "same", "secondary_container": "same", "secondary_audio": "same"}))
	if same.String("target_codec") != "hevc" || same.String("container") != "mkv" || same.String("audio_codec") != "copy" {
		t.Errorf("same-as-main not honoured: %v", same)
	}
}

func TestValidateConfig(t *testing.T) {
	p := New()
	ok := []map[string]any{
		{},                          // disabled
		{"secondary_suffix": ""},    // disabled: suffix ignored
		{"secondary_enabled": true}, // default ".compat"
		{"secondary_enabled": true, "secondary_suffix": " (720p)"},
		{"secondary_enabled": true, "secondary_suffix": "-mobile[1]"},
	}
	for _, o := range ok {
		if err := p.ValidateConfig(cfg(o)); err != nil {
			t.Errorf("%v: unexpected %v", o, err)
		}
	}
	bad := []string{"", ".", "..", "/x", `a\b`, "../up", strings.Repeat("a", 41), "a:b"}
	for _, s := range bad {
		if err := p.ValidateConfig(cfg(map[string]any{"secondary_enabled": true, "secondary_suffix": s})); err == nil {
			t.Errorf("suffix %q should be rejected", s)
		}
	}
	var _ plugin.ConfigValidator = p
}
