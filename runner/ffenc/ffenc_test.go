package ffenc

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fakeFFmpeg writes a script that prints an `ffmpeg -encoders` listing.
func fakeFFmpeg(t *testing.T, listing string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stub")
	}
	p := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat <<'X'\n"+listing+"X\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

const header = "Encoders:\n V..... = Video\n A..... = Audio\n ------\n"

func TestAACPrefersLibfdk(t *testing.T) {
	bin := fakeFFmpeg(t, header+
		" V....D libx264              libx264 H.264 / AVC\n"+
		" A....D aac                  AAC (Advanced Audio Coding)\n"+
		" A....D libfdk_aac           Fraunhofer FDK AAC (codec aac)\n"+
		" A....D ac3                  ATSC A/52A (AC-3)\n")
	if enc, fb := AAC(bin); enc != "libfdk_aac" || fb {
		t.Fatalf("AAC = %q fallback=%v, want libfdk_aac", enc, fb)
	}
	if !Has(bin, "ac3") || Has(bin, "libx264") {
		t.Fatal("only audio encoders should be listed")
	}
}

func TestAACFallsBack(t *testing.T) {
	bin := fakeFFmpeg(t, header+" A....D aac                  AAC (Advanced Audio Coding)\n")
	if enc, fb := AAC(bin); enc != "aac" || !fb {
		t.Fatalf("AAC = %q fallback=%v, want aac fallback", enc, fb)
	}
	if enc, fb := AAC(filepath.Join(t.TempDir(), "missing")); enc != "aac" || !fb {
		t.Fatalf("missing binary: AAC = %q fallback=%v", enc, fb)
	}
}
