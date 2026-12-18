// Package ffenc picks FFmpeg audio encoders based on what the local FFmpeg
// build supports. It is shared by the FFmpeg video and audio plugin modules
// without either importing the other.
package ffenc

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var (
	mu    sync.Mutex
	cache = map[string]map[string]bool{} // ffmpeg binary → encoder names
)

// Has reports whether the FFmpeg binary at bin was built with encoder name.
// The encoder list is read once per binary and cached.
func Has(bin, name string) bool {
	mu.Lock()
	defer mu.Unlock()
	encs, ok := cache[bin]
	if !ok {
		encs = map[string]bool{}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := exec.CommandContext(ctx, bin, "-hide_banner", "-encoders").Output()
		cancel()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				// " A....D libfdk_aac           Fraunhofer FDK AAC (codec aac)"
				f := strings.Fields(line)
				if len(f) >= 2 && len(f[0]) == 6 && f[0][0] == 'A' {
					encs[f[1]] = true
				}
			}
			cache[bin] = encs // only cache a successful read
		}
	}
	return encs[name]
}

// AAC returns the AAC encoder to use: libfdk_aac (Fraunhofer FDK, preferred)
// when the FFmpeg build includes it, otherwise FFmpeg's native "aac".
// fallback is true when libfdk_aac was wanted but is not available.
func AAC(bin string) (encoder string, fallback bool) {
	if Has(bin, "libfdk_aac") {
		return "libfdk_aac", false
	}
	return "aac", true
}

// FallbackNote explains a libfdk_aac → aac fallback in job logs.
const FallbackNote = "libfdk_aac is not available in this node's FFmpeg build (it is non-free and not included in distro FFmpeg packages); " +
	"using FFmpeg's native aac encoder instead. Point KF_FFMPEG at an FFmpeg built with --enable-libfdk-aac --enable-nonfree to use libfdk_aac."
