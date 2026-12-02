package builder

import (
	"strings"
	"testing"
)

func TestParseWith(t *testing.T) {
	m, err := ParseWith("github.com/acme/kf-x@v1.2.0=../kf-x")
	if err != nil || m.Path != "github.com/acme/kf-x" || m.Version != "v1.2.0" || m.Replace != "../kf-x" {
		t.Fatalf("%+v %v", m, err)
	}
	if m.String() != "github.com/acme/kf-x@v1.2.0=../kf-x" {
		t.Fatalf("round trip: %s", m.String())
	}
	if _, err := ParseWith("not a path"); err == nil {
		t.Fatal("accepted invalid path")
	}
}

func TestGenerate(t *testing.T) {
	s := Spec{CoreVersion: "v0.3.0", Modules: []Module{
		{Path: "github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg"},
		{Path: "github.com/acme/kf-x", Version: "v1.2.0", Replace: "../kf x"},
	}}
	sn := Generate(s, SnippetOptions{Requires: map[string][]string{"github.com/acme/kf-x": {"whisper"}}})
	for _, want := range []string{"kfbuild build v0.3.0", "--with github.com/novapixel1010/kyberforge/runner/plugin/ffmpeg", "'github.com/acme/kf-x@v1.2.0=../kf x'"} {
		if !strings.Contains(sn.KFBuild, want) {
			t.Errorf("kfbuild missing %q:\n%s", want, sn.KFBuild)
		}
	}
	if strings.Contains(sn.Dockerfile, "../kf x") || !strings.Contains(sn.Dockerfile, "FROM ghcr.io/novapixel1010/kyberforge:v0.3.0") || !strings.Contains(sn.Dockerfile, "needs `whisper`") {
		t.Errorf("dockerfile wrong:\n%s", sn.Dockerfile)
	}
	if !strings.Contains(sn.DockerBuild, "#v0.3.0") || len(sn.Warnings) != 1 {
		t.Errorf("docker build / warnings wrong: %s %v", sn.DockerBuild, sn.Warnings)
	}
	src := s.MainSource()
	if !strings.Contains(src, `_ "github.com/acme/kf-x"`) || !strings.Contains(src, "kyberforge.Main()") {
		t.Errorf("main.go wrong:\n%s", src)
	}
}
