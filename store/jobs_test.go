package store

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestClaimRespectsHighResAndPlugins(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	hd := &Job{SourcePath: "/m/a.mkv", RelPath: "a.mkv", PluginID: "ffmpeg", HighRes: true, Width: 1920, Height: 1080}
	sd := &Job{SourcePath: "/m/b.mkv", RelPath: "b.mkv", PluginID: "ffmpeg", Width: 1280, Height: 720}
	lz := &Job{SourcePath: "/m/c.log", RelPath: "c.log", PluginID: "lz4"}
	for _, j := range []*Job{hd, sd, lz} {
		if _, err := s.EnqueueJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	// A node not allowed to take high-res jobs skips the 1080p job.
	j, err := s.ClaimJob(ctx, ClaimParams{NodeID: "n1", WorkerID: "w1", PluginIDs: []string{"ffmpeg"}, AllowHighRes: false, LeaseSeconds: 60})
	if err != nil || j == nil || j.ID != sd.ID {
		t.Fatalf("expected SD job, got %+v err=%v", j, err)
	}
	// Nothing left for that node with only ffmpeg support.
	if j, _ := s.ClaimJob(ctx, ClaimParams{NodeID: "n1", WorkerID: "w2", PluginIDs: []string{"ffmpeg"}, LeaseSeconds: 60}); j != nil {
		t.Fatalf("expected no job, got %d", j.ID)
	}
	j, _ = s.ClaimJob(ctx, ClaimParams{NodeID: "n2", WorkerID: "w1", PluginIDs: []string{"ffmpeg", "lz4"}, AllowHighRes: true, LeaseSeconds: 60})
	if j == nil || j.ID != hd.ID || j.Attempts != 1 || j.Status != JobRunning {
		t.Fatalf("expected HD job leased, got %+v", j)
	}
}

func TestLeaseExpiryRequeuesThenFails(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	j := &Job{SourcePath: "/m/a.mkv", RelPath: "a.mkv", PluginID: "ffmpeg", MaxAttempts: 2}
	s.EnqueueJob(ctx, j)
	for attempt := 1; attempt <= 2; attempt++ {
		c, _ := s.ClaimJob(ctx, ClaimParams{NodeID: "n1", NodeName: "box", WorkerID: "w1", PluginIDs: []string{"ffmpeg"}, LeaseSeconds: -1})
		if c == nil {
			t.Fatalf("attempt %d: claim failed", attempt)
		}
		rs, err := s.ReapExpiredLeases(ctx)
		if err != nil || len(rs) != 1 {
			t.Fatalf("reap: %v %d", err, len(rs))
		}
		got, _ := s.GetJob(ctx, j.ID)
		want := JobQueued
		if attempt == 2 {
			want = JobFailed
		}
		if got.Status != want || got.Error == "" {
			t.Fatalf("attempt %d: status=%s error=%q", attempt, got.Status, got.Error)
		}
	}
	// Stale worker reporting after losing the lease is rejected.
	if _, err := s.UpdateProgress(ctx, j.ID, "n1", ProgressUpdate{Progress: 0.5}, 60); err != ErrLeaseLost {
		t.Fatalf("expected ErrLeaseLost, got %v", err)
	}
}

func TestEnqueueDedupesActiveFile(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	a := &Job{FileID: 7, SourcePath: "/m/a.mkv", RelPath: "a.mkv", PluginID: "ffmpeg"}
	if ok, _ := s.EnqueueJob(ctx, a); !ok {
		t.Fatal("first enqueue should succeed")
	}
	if ok, _ := s.EnqueueJob(ctx, &Job{FileID: 7, SourcePath: "/m/a.mkv", RelPath: "a.mkv", PluginID: "ffmpeg"}); ok {
		t.Fatal("duplicate enqueue should be skipped")
	}
}

func TestHighResRules(t *testing.T) {
	f := ResolutionFilter{MinHeight: 1080, MinWidth: 1920}
	cases := []struct {
		w, h int
		want bool
	}{{1920, 1080, true}, {1920, 800, true}, {1440, 1080, true}, {1280, 720, false}, {3840, 2160, true}}
	for _, c := range cases {
		if got := f.IsHighRes(c.w, c.h); got != c.want {
			t.Errorf("%dx%d: got %v", c.w, c.h, got)
		}
	}
	h := HighResNodes{Enabled: true, AllowedNodes: []string{"gpu"}}
	if h.NodeMayClaimHighRes("cpu") || !h.NodeMayClaimHighRes("gpu") {
		t.Error("node restriction wrong")
	}
}
