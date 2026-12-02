// Package version exposes build metadata injected at link time via -ldflags.
package version

import (
	"runtime"
	"runtime/debug"
)

// These are overridden at build time:
//
//	-X github.com/novapixel1010/kyberforge/internal/version.Version=v0.1.0
//	-X github.com/novapixel1010/kyberforge/internal/version.Commit=abc1234
//	-X github.com/novapixel1010/kyberforge/internal/version.BuildDate=2026-01-01T00:00:00Z
var (
	Version   = "dev"
	Commit    = ""
	BuildDate = ""
)

// Info is the serialisable build information shown on the About page.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Modified  bool   `json:"modified"`
}

// Get returns build info, falling back to VCS data embedded by the Go toolchain.
func Get() Info {
	info := Info{
		Version:   Version,
		Commit:    Commit,
		BuildDate: BuildDate,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if info.Commit == "" {
					info.Commit = s.Value
				}
			case "vcs.time":
				if info.BuildDate == "" {
					info.BuildDate = s.Value
				}
			case "vcs.modified":
				info.Modified = s.Value == "true"
			}
		}
	}
	if len(info.Commit) > 12 {
		info.Commit = info.Commit[:12]
	}
	return info
}
