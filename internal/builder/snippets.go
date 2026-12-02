package builder

import (
	"fmt"
	"strings"

	"github.com/novapixel1010/kyberforge/runner/modules"
)

// Snippets are copy-ready build instructions for a module set.
type Snippets struct {
	KFBuild     string   `json:"kfbuild"`
	Dockerfile  string   `json:"dockerfile"`
	Compose     string   `json:"compose"`
	DockerBuild string   `json:"docker_build"`
	Modules     []string `json:"modules"`
	Warnings    []string `json:"warnings"`
}

// SnippetOptions tune the generated text.
type SnippetOptions struct {
	Image     string // official runtime image, e.g. ghcr.io/novapixel1010/kyberforge
	ImageTag  string // tag of the runtime image matching CoreVersion
	GitURL    string // repository for building from source
	GoVersion string // golang image tag for the builder stage
	Requires  map[string][]string
}

func shq(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@=+~", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Generate renders the kfbuild command, a builder-pattern Dockerfile, a
// Compose snippet and a docker build-from-source command.
func Generate(s Spec, o SnippetOptions) Snippets {
	if o.Image == "" {
		o.Image = "ghcr.io/novapixel1010/kyberforge"
	}
	if o.GitURL == "" {
		o.GitURL = "https://github.com/novapixel1010/kyberforge.git"
	}
	if o.GoVersion == "" {
		o.GoVersion = "1.24"
	}
	core := s.coreVersion()
	tag := o.ImageTag
	if tag == "" {
		tag = "latest"
		if strings.HasPrefix(core, "v") && !strings.Contains(core, "-") {
			tag = core
		}
	}
	sn := Snippets{Modules: []string{}, Warnings: []string{}}
	var withCLI, withDocker []string
	hasReplace := false
	for _, m := range s.Modules {
		sn.Modules = append(sn.Modules, m.String())
		withCLI = append(withCLI, "  --with "+shq(m.String()))
		dm := m
		if dm.Replace != "" {
			hasReplace = true
			dm.Replace = ""
		}
		withDocker = append(withDocker, dm.String())
	}
	if len(s.Modules) == 0 {
		sn.Warnings = append(sn.Warnings, "No modules selected: the binary would contain no plugins and could not process any job.")
	}
	if hasReplace {
		sn.Warnings = append(sn.Warnings, "Local replace paths only work with the kfbuild CLI on the machine that has those directories; the Docker snippets fetch the published module versions instead.")
	}

	out := s.Output
	if out == "" {
		out = "./kyberforge"
	}
	lines := append([]string{"kfbuild build " + shq(core)}, withCLI...)
	lines = append(lines, "  --output "+shq(out))
	sn.KFBuild = "# 1. install the builder (needs Go " + o.GoVersion + "+)\n" +
		"go install " + modules.CoreModule + "/cmd/kfbuild@latest\n\n" +
		"# 2. build the binary with your module selection\n" +
		strings.Join(lines, " \\\n") + "\n\n" +
		"# 3. verify, then replace the running binary and restart the service\n" +
		shq(out) + " list-modules"

	var req []string
	for _, m := range s.Modules {
		for _, r := range o.Requires[m.Path] {
			req = append(req, fmt.Sprintf("#   %s needs `%s` at runtime", m.Path, r))
		}
	}
	reqNote := ""
	if len(req) > 0 {
		reqNote = "\n# Runtime tools required by your modules (the official image already ships ffmpeg, ffprobe and lz4;\n# install anything else here with apt-get):\n" + strings.Join(req, "\n") + "\n"
	}
	dockerWith := make([]string, len(withDocker))
	for i, w := range withDocker {
		dockerWith[i] = "      --with " + shq(w)
	}
	sn.Dockerfile = fmt.Sprintf(`# Dockerfile.kyberforge — custom KyberForge build (xcaddy-style builder pattern)
FROM golang:%s-bookworm AS builder
RUN go install %s/cmd/kfbuild@latest
RUN kfbuild build %s \
%s \
      --output /out/kyberforge

FROM %s:%s
COPY --from=builder /out/kyberforge /usr/local/bin/kyberforge
%s`, o.GoVersion, modules.CoreModule, shq(core), strings.Join(dockerWith, " \\\n"), o.Image, tag, reqNote)

	sn.Compose = fmt.Sprintf(`# docker-compose.yml — build the image above, then: docker compose up -d --build
services:
  kyberforge:
    image: kyberforge:custom
    build:
      context: .
      dockerfile: Dockerfile.kyberforge
    container_name: kyberforge
    restart: unless-stopped
    ports:
      - "8888:8888"
    environment:
      - PUID=1001
      - PGID=1001
      - TZ=America/Denver
    volumes:
      - ./config:/config
      - /tmp/unmanic:/tmp/unmanic
      - /path/to/library:/media/files
      - /path/to/finished:/media/movies
    devices:
      - /dev/dri:/dev/dri`)

	ref := "main"
	if strings.HasPrefix(core, "v") && !strings.Contains(core, "-") {
		ref = core
	}
	sn.DockerBuild = fmt.Sprintf("# build the full image from source with your module set (KF_MODULES)\ndocker build \\\n  --build-arg KF_MODULES=%s \\\n  -t kyberforge:custom \\\n  %s#%s",
		shq(strings.Join(withDocker, " ")), o.GitURL, ref)
	return sn
}
