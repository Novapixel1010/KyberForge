package runner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/store"
)

type finalizeEnv struct {
	ctx      context.Context
	st       *store.Store
	sched    *Scheduler
	src, dst string
	work     string
}

func newFinalizeEnv(t *testing.T) *finalizeEnv {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := t.TempDir()
	e := &finalizeEnv{ctx: ctx, st: st, src: filepath.Join(root, "files"), dst: filepath.Join(root, "movies"), work: t.TempDir()}
	os.MkdirAll(filepath.Join(e.src, "show"), 0o755)
	os.WriteFile(filepath.Join(e.src, "show", "ep.mkv"), []byte("source"), 0o644)
	ls := store.DefaultLibrarySettings()
	ls.SourceDir, ls.DestDir = e.src, e.dst
	st.SetLibrary(ctx, ls)
	st.UpsertNode(ctx, &store.Node{ID: "n1", Name: "local", WorkersEnabled: true, WorkerCount: 1})
	e.sched = &Scheduler{Store: st, Registry: plugin.NewRegistry(), Log: log}
	return e
}

func (e *finalizeEnv) claim(t *testing.T) *store.Job {
	t.Helper()
	j := &store.Job{SourcePath: filepath.Join(e.src, "show", "ep.mkv"), RelPath: "show/ep.mkv", PluginID: "x", Size: 6}
	e.st.EnqueueJob(e.ctx, j)
	c, err := e.st.ClaimJob(e.ctx, store.ClaimParams{NodeID: "n1", NodeName: "local", WorkerID: "w1", PluginIDs: []string{"x"}, AllowHighRes: true, LeaseSeconds: 60})
	if err != nil || c == nil {
		t.Fatalf("claim: %v", err)
	}
	return c
}

func (e *finalizeEnv) file(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(e.work, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFinalizePrimaryOnlyUnchanged(t *testing.T) {
	e := newFinalizeEnv(t)
	j := e.claim(t)
	p := Produced{Primary: Artifact{Role: "primary", Path: e.file(t, "ep.mp4", "main"), Name: "ep.mp4", Width: 1920, Height: 1080}, Note: "ok"}
	if err := e.sched.Finalize(e.ctx, "n1", j.ID, p); err != nil {
		t.Fatal(err)
	}
	got, _ := e.st.GetJob(e.ctx, j.ID)
	if got.Status != "completed" || got.OutputPath != filepath.Join(e.dst, "show", "ep.mp4") || len(got.Outputs) != 1 || got.Outputs[0].Role != "primary" {
		t.Fatalf("unexpected job: %+v", got)
	}
	if strings.Contains(got.Note, "secondary") {
		t.Fatalf("note mentions secondary: %s", got.Note)
	}
}

func TestFinalizeWithSecondary(t *testing.T) {
	e := newFinalizeEnv(t)
	j := e.claim(t)
	p := Produced{Note: "ok",
		Primary: Artifact{Role: "primary", Path: e.file(t, "ep.mkv", "main"), Name: "ep.mkv", Width: 3840, Height: 2160},
		Extra:   []Artifact{{Role: "secondary", Path: e.file(t, "secondary/ep.compat.mp4", "compat"), Name: "ep.compat.mp4", Width: 1280, Height: 720, Codec: "h264", Downscaled: true}},
	}
	if err := e.sched.Finalize(e.ctx, "n1", j.ID, p); err != nil {
		t.Fatal(err)
	}
	got, _ := e.st.GetJob(e.ctx, j.ID)
	if len(got.Outputs) != 2 {
		t.Fatalf("outputs: %+v", got.Outputs)
	}
	sec := got.Outputs[1]
	if sec.Role != "secondary" || !sec.Downscaled || sec.Width != 1280 || sec.Path != filepath.Join(e.dst, "show", "ep.compat.mp4") || sec.Size != 6 {
		t.Fatalf("secondary output: %+v", sec)
	}
	if !strings.Contains(got.Note, "secondary ep.compat.mp4 (1280x720 downscaled") {
		t.Fatalf("note: %s", got.Note)
	}
	for _, f := range []string{"ep.mkv", "ep.compat.mp4"} {
		if _, err := os.Stat(filepath.Join(e.dst, "show", f)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFinalizeRollsBackWhenPrimaryFails(t *testing.T) {
	e := newFinalizeEnv(t)
	j := e.claim(t)
	p := Produced{
		Primary: Artifact{Role: "primary", Path: filepath.Join(e.work, "missing.mkv"), Name: "ep.mkv"},
		Extra:   []Artifact{{Role: "secondary", Path: e.file(t, "ep.compat.mp4", "compat"), Name: "ep.compat.mp4"}},
	}
	if err := e.sched.Finalize(e.ctx, "n1", j.ID, p); err == nil {
		t.Fatal("expected failure")
	}
	if _, err := os.Stat(filepath.Join(e.dst, "show", "ep.compat.mp4")); !os.IsNotExist(err) {
		t.Fatalf("secondary output left behind after failed delivery: %v", err)
	}
	if got, _ := e.st.GetJob(e.ctx, j.ID); got.Status == "completed" {
		t.Fatal("job must not complete")
	}
}

func TestFinalizeCollisions(t *testing.T) {
	e := newFinalizeEnv(t)
	j := e.claim(t)
	cases := map[string]Produced{
		"same as primary": {Primary: Artifact{Path: e.file(t, "a.mkv", "m"), Name: "ep.mkv"},
			Extra: []Artifact{{Role: "secondary", Path: e.file(t, "b.mkv", "s"), Name: "EP.mkv"}}},
		"between extras": {Primary: Artifact{Path: e.file(t, "a.mkv", "m"), Name: "ep.mkv"},
			Extra: []Artifact{{Role: "secondary", Path: e.file(t, "b.mp4", "s"), Name: "ep.c.mp4"}, {Role: "tertiary", Path: e.file(t, "c.mp4", "t"), Name: "ep.c.mp4"}}},
		"no name": {Primary: Artifact{Path: e.file(t, "a.mkv", "m"), Name: "ep.mkv"},
			Extra: []Artifact{{Role: "secondary", Path: e.file(t, "b.mp4", "s")}}},
	}
	for name, p := range cases {
		if err := e.sched.Finalize(e.ctx, "n1", j.ID, p); err == nil {
			t.Errorf("%s: expected collision error", name)
		}
	}
	// Nothing was moved by any rejected plan.
	if ents, _ := os.ReadDir(filepath.Join(e.dst, "show")); len(ents) != 0 {
		t.Fatalf("files delivered despite collision: %v", ents)
	}

	// An extra may never overwrite the source, even when output == source dir.
	ls, _ := e.st.Library(e.ctx)
	ls.DestDir = ""
	e.st.SetLibrary(e.ctx, ls)
	_, _, err := planDests(ls, j, Produced{Primary: Artifact{Name: "ep.mp4"}, Extra: []Artifact{{Role: "secondary", Name: "ep.mkv"}}})
	if err == nil || !strings.Contains(err.Error(), "source") {
		t.Fatalf("expected source-overwrite error, got %v", err)
	}
}
