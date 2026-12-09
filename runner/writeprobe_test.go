package runner

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/store"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// The probe must never delete files in the destination: deletes over SMB
// while a handle is open leave .smbdelete files behind.
func TestProbeWritableRewritesInPlace(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 50; i++ {
		if err := ProbeWritable(dir, NodeWriteProbe); err != nil {
			t.Fatal(err)
		}
	}
	if got := names(t, dir); len(got) != 1 || got[0] != NodeWriteProbe {
		t.Fatalf("destination should only hold the single probe file, got %v", got)
	}
	// Upgrading from the old create+delete probe: an existing file is reused.
	before, _ := os.Stat(filepath.Join(dir, NodeWriteProbe))
	if err := ProbeWritable(dir, NodeWriteProbe); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(filepath.Join(dir, NodeWriteProbe))
	if !os.SameFile(before, after) {
		t.Fatal("probe file was replaced instead of rewritten in place")
	}
}

func TestProbeWritableErrors(t *testing.T) {
	if err := ProbeWritable(filepath.Join(t.TempDir(), "missing"), NodeWriteProbe); err == nil || !os.IsNotExist(err) {
		t.Fatalf("expected not-exist error, got %v", err)
	}
	if os.Geteuid() == 0 {
		t.Skip("permission checks don't apply to root")
	}
	ro := t.TempDir()
	os.Chmod(ro, 0o555)
	defer os.Chmod(ro, 0o755)
	if err := ProbeWritable(ro, NodeWriteProbe); err == nil {
		t.Fatal("read-only directory reported writable")
	}
	// An existing probe owned by someone else (simulated: read-only file) in
	// a writable directory falls back to a temp file and still succeeds.
	rw := t.TempDir()
	p := filepath.Join(rw, NodeWriteProbe)
	os.WriteFile(p, []byte("x"), 0o444)
	if err := ProbeWritable(rw, NodeWriteProbe); err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if got := names(t, rw); len(got) != 1 {
		t.Fatalf("fallback left files behind: %v", got)
	}
}

// A shared-mode node re-checks mounts every minute; the write test (which
// touches the share) runs at most every 10 minutes once the mounts are OK.
func TestCheckMountsThrottlesWriteProbe(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "files"), filepath.Join(root, "movies")
	os.MkdirAll(src, 0o755)
	os.MkdirAll(dst, 0o755)
	a := &Agent{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sync: &plugins.NodeSync{}}
	cfg := NodeConfig{TransferMode: store.TransferShared, SourceDir: src, DestDir: dst}

	a.checkMounts(cfg)
	if !a.hw.Mounts.OK() || a.hw.Mounts.WriteCheckedTS == 0 {
		t.Fatalf("first check: %+v", a.hw.Mounts)
	}
	probe := filepath.Join(dst, NodeWriteProbe)
	os.Remove(probe) // detect whether the next check writes again

	a.hw.Mounts.CheckedTS -= 61 // a minute later: read-only re-check only
	a.checkMounts(cfg)
	if _, err := os.Stat(probe); !os.IsNotExist(err) {
		t.Fatal("write probe ran again within 10 minutes")
	}
	if !a.hw.Mounts.OK() {
		t.Fatalf("mounts should stay OK: %+v", a.hw.Mounts)
	}

	a.hw.Mounts.CheckedTS -= 61
	a.hw.Mounts.WriteCheckedTS -= int64((10 * time.Minute).Seconds())
	a.checkMounts(cfg)
	if _, err := os.Stat(probe); err != nil {
		t.Fatal("write probe should run again after 10 minutes")
	}
	if got := names(t, dst); len(got) != 1 {
		t.Fatalf("destination should only hold the probe file, got %v", got)
	}
}
