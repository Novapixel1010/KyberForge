package audio

import (
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
)

func cfg(over map[string]any) plugin.Config {
	return plugin.Resolve(New().Manifest(), over)
}

func audioInfo(codec string, ch int) *probe.Info {
	return &probe.Info{Duration: 200, Streams: []probe.Stream{{CodecType: "audio", CodecName: codec, Channels: ch}}}
}

func TestAccepts(t *testing.T) {
	c := cfg(nil) // aac target, skip_if_target on
	cases := []struct {
		name string
		cand plugin.Candidate
		want bool
	}{
		{"flac", plugin.Candidate{Ext: ".flac", Probe: audioInfo("flac", 2)}, true},
		{"wav", plugin.Candidate{Ext: ".wav", Probe: audioInfo("pcm_s16le", 2)}, true},
		{"already aac", plugin.Candidate{Ext: ".m4a", Probe: audioInfo("aac", 2)}, false},
		{"video file ext", plugin.Candidate{Ext: ".mkv", Probe: audioInfo("flac", 2)}, false},
		{"has video", plugin.Candidate{Ext: ".mp3", Probe: &probe.Info{Width: 640, Height: 480, Streams: []probe.Stream{{CodecType: "audio", CodecName: "mp3"}}}}, false},
		{"not probed", plugin.Candidate{Ext: ".flac"}, false},
		{"no audio", plugin.Candidate{Ext: ".flac", Probe: &probe.Info{}}, false},
	}
	for _, tc := range cases {
		if got, why := New().Accepts(tc.cand, c); got != tc.want {
			t.Errorf("%s: Accepts = %v (%s), want %v", tc.name, got, why, tc.want)
		}
	}
	if ok, _ := New().Accepts(plugin.Candidate{Ext: ".m4a", Probe: audioInfo("aac", 2)}, cfg(map[string]any{"skip_if_target": false})); !ok {
		t.Error("skip_if_target=false should accept files already in the target codec")
	}
}

func TestBuildArgs(t *testing.T) {
	a := strings.Join(BuildArgs("in.flac", "out.m4a", cfg(nil), "libfdk_aac", 2), " ")
	for _, want := range []string{"-map 0:a:0", "-map_metadata 0", "-map 0:v? -c:v copy -disposition:v attached_pic", "-c:a libfdk_aac", "-b:a 256k", "-movflags +faststart"} {
		if !strings.Contains(a, want) {
			t.Errorf("aac: missing %q in %s", want, a)
		}
	}
	if !strings.HasSuffix(a, " out.m4a") {
		t.Errorf("output must be last: %s", a)
	}

	f := strings.Join(BuildArgs("in.wav", "out.flac", cfg(map[string]any{"target_codec": "flac"}), "flac", 2), " ")
	if !strings.Contains(f, "-c:a flac") || strings.Contains(f, "-b:a") {
		t.Errorf("flac is lossless and takes no bitrate: %s", f)
	}

	ac := strings.Join(BuildArgs("in.flac", "out.ac3", cfg(map[string]any{"target_codec": "ac3", "bitrate": "640k"}), "ac3", 8), " ")
	for _, want := range []string{"-vn", "-c:a ac3", "-b:a 640k", "-ac 6"} {
		if !strings.Contains(ac, want) {
			t.Errorf("ac3: missing %q in %s", want, ac)
		}
	}
	if s := strings.Join(BuildArgs("in.flac", "out.ac3", cfg(map[string]any{"target_codec": "ac3"}), "ac3", 6), " "); strings.Contains(s, "-ac ") {
		t.Errorf("5.1 source must not be downmixed: %s", s)
	}

	m := strings.Join(BuildArgs("in.flac", "out.mp3", cfg(map[string]any{"target_codec": "mp3", "channels": "2"}), "libmp3lame", 6), " ")
	for _, want := range []string{"-c:a libmp3lame", "-ac 2", "-id3v2_version 3"} {
		if !strings.Contains(m, want) {
			t.Errorf("mp3: missing %q in %s", want, m)
		}
	}
}
