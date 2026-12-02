package runner

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/store"
)

// DetectHardware inspects the local machine: CPUs, GPUs, ffmpeg encoders and
// which plugins can run here (all required binaries present).
func DetectHardware(ctx context.Context, reg *plugin.Registry) store.Hardware {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hw := store.Hardware{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(),
		RenderDevices: []string{}, NvidiaGPUs: []string{}, HWEncoders: []string{}, Binaries: []string{}, Plugins: []string{}}
	hw.Hostname, _ = os.Hostname()
	hw.MemoryBytes = memTotal()
	if m, _ := filepath.Glob("/dev/dri/renderD*"); len(m) > 0 {
		hw.RenderDevices = m
	}
	for _, bin := range []string{"ffmpeg", "ffprobe", "lz4", "nvidia-smi", "vainfo"} {
		if _, err := exec.LookPath(bin); err == nil {
			hw.Binaries = append(hw.Binaries, bin)
		}
	}
	if has(hw.Binaries, "nvidia-smi") {
		if out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name", "--format=csv,noheader").Output(); err == nil {
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if l = strings.TrimSpace(l); l != "" {
					hw.NvidiaGPUs = append(hw.NvidiaGPUs, l)
				}
			}
		}
	}
	if has(hw.Binaries, "ffmpeg") {
		if out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-version").Output(); err == nil {
			first, _, _ := strings.Cut(string(out), "\n")
			hw.FFmpegVersion = strings.TrimPrefix(strings.TrimSpace(first), "ffmpeg version ")
			if i := strings.Index(hw.FFmpegVersion, " Copyright"); i > 0 {
				hw.FFmpegVersion = hw.FFmpegVersion[:i]
			}
		}
		if out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-encoders").Output(); err == nil {
			sc := bufio.NewScanner(strings.NewReader(string(out)))
			for sc.Scan() {
				f := strings.Fields(sc.Text())
				if len(f) < 2 {
					continue
				}
				name := f[1]
				for _, suf := range []string{"_vaapi", "_qsv", "_nvenc"} {
					if strings.HasSuffix(name, suf) && (strings.HasPrefix(name, "h264") || strings.HasPrefix(name, "hevc") || strings.HasPrefix(name, "av1")) {
						hw.HWEncoders = append(hw.HWEncoders, name)
					}
				}
			}
		}
	}
	hw.Plugins, hw.PluginVersions = SupportedPlugins(reg, hw.Binaries)
	sort.Strings(hw.HWEncoders)
	return hw
}

// SupportedPlugins lists registered plugins whose required binaries exist,
// with their versions. Required binaries not in the probed list are looked up
// on PATH (repository plugins may need tools beyond ffmpeg/lz4).
func SupportedPlugins(reg *plugin.Registry, binaries []string) ([]string, map[string]string) {
	ids := []string{}
	versions := map[string]string{}
	for _, e := range reg.All() {
		m := e.Manifest()
		ok := true
		for _, req := range m.Requires {
			if !has(binaries, req) {
				if _, err := exec.LookPath(req); err != nil {
					ok = false
				}
			}
		}
		if ok {
			ids = append(ids, m.ID)
			versions[m.ID] = m.Version
		}
	}
	return ids, versions
}

func has(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

func memTotal() uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "MemTotal:") {
			var kb uint64
			fields := strings.Fields(sc.Text())
			if len(fields) >= 2 {
				for _, c := range fields[1] {
					kb = kb*10 + uint64(c-'0')
				}
			}
			return kb * 1024
		}
	}
	return 0
}
