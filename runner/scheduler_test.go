package runner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/store"
)

func TestFinalizePlacedSharedMode(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lib := t.TempDir()
	src, dst := filepath.Join(lib, "files"), filepath.Join(lib, "movies")
	os.MkdirAll(filepath.Join(src, "show"), 0o755)
	os.WriteFile(filepath.Join(src, "show", "ep.mkv"), []byte("source"), 0o644)
	ls := store.DefaultLibrarySettings()
	ls.SourceDir, ls.DestDir = src, dst
	st.SetLibrary(ctx, ls)
	st.UpsertNode(ctx, &store.Node{ID: "n1", Name: "wsl", WorkersEnabled: true, WorkerCount: 1, TransferMode: store.TransferShared})
	sched := &Scheduler{Store: st, Registry: plugin.NewRegistry(), Log: log, VisibilityWait: 300 * time.Millisecond}

	claim := func() *store.Job {
		j := &store.Job{SourcePath: filepath.Join(src, "show", "ep.mkv"), RelPath: "show/ep.mkv", PluginID: "x", Size: 6}
		st.EnqueueJob(ctx, j)
		c, err := st.ClaimJob(ctx, store.ClaimParams{NodeID: "n1", NodeName: "wsl", WorkerID: "w1", PluginIDs: []string{"x"}, AllowHighRes: true, LeaseSeconds: 60})
		if err != nil || c == nil {
			t.Fatalf("claim: %v", err)
		}
		return c
	}
	want := filepath.Join(dst, "show", "ep.mp4")

	// 1. The node reports a file the coordinator cannot see (mount mismatch).
	j := claim()
	err = sched.FinalizePlaced(ctx, "n1", j.ID, Produced{Primary: Artifact{Path: want}, Note: "ok"})
	if err == nil || !strings.Contains(err.Error(), "container paths") {
		t.Fatalf("expected explicit mount-mismatch error, got %v", err)
	}
	// 2. A path outside this job's destination is refused.
	if err := sched.FinalizePlaced(ctx, "n1", j.ID, Produced{Primary: Artifact{Path: "/etc/passwd"}, Note: "ok"}); err == nil || !strings.Contains(err.Error(), "belongs at") {
		t.Fatalf("expected wrong-path error, got %v", err)
	}
	// 3. The file is visible: the job completes with the placed path.
	os.MkdirAll(filepath.Dir(want), 0o755)
	os.WriteFile(want, []byte("output!"), 0o644)
	if err := sched.FinalizePlaced(ctx, "n1", j.ID, Produced{Primary: Artifact{Path: want}, Note: "remuxed"}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetJob(ctx, j.ID)
	if got.Status != store.JobCompleted || got.OutputPath != want || got.OutputSize != 7 {
		t.Fatalf("job not completed correctly: %+v", got)
	}
	// 4. A late report after completion is a lost lease, not a second completion.
	if err := sched.FinalizePlaced(ctx, "n1", j.ID, Produced{Primary: Artifact{Path: want}, Note: "again"}); err != store.ErrLeaseLost {
		t.Fatalf("expected ErrLeaseLost, got %v", err)
	}
}

func TestClaimSkipsSharedNodeWithBrokenMounts(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, _ := store.Open(ctx, t.TempDir(), log)
	defer st.Close()
	n := &store.Node{ID: "n1", Name: "wsl", WorkersEnabled: true, WorkerCount: 1, TransferMode: store.TransferShared}
	n.Hardware.Mounts = &store.MountCheck{SourceDir: "/media/files", Error: "source /media/files not found on this node"}
	st.UpsertNode(ctx, n)
	sched := &Scheduler{Store: st, Registry: plugin.NewRegistry(), Log: log, VisibilityWait: 300 * time.Millisecond}
	st.EnqueueJob(ctx, &store.Job{SourcePath: "/media/files/a.mkv", RelPath: "a.mkv", PluginID: "x"})
	if a, err := sched.Claim(ctx, "n1", "w1"); err != nil || a != nil {
		t.Fatalf("broken shared node must not claim: %+v %v", a, err)
	}
}
