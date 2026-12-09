package runner

import (
	"context"
	"errors"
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

type placedEnv struct {
	ctx      context.Context
	st       *store.Store
	sched    *Scheduler
	src, dst string
	n        int
}

func newPlacedEnv(t *testing.T, wait time.Duration) *placedEnv {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := t.TempDir()
	e := &placedEnv{ctx: ctx, st: st, src: filepath.Join(root, "files"), dst: filepath.Join(root, "movies")}
	os.MkdirAll(e.src, 0o755)
	os.MkdirAll(e.dst, 0o755)
	ls := store.DefaultLibrarySettings()
	ls.SourceDir, ls.DestDir = e.src, e.dst
	st.SetLibrary(ctx, ls)
	st.UpsertNode(ctx, &store.Node{ID: "n1", Name: "DESKTOP-G2GGGO5", WorkersEnabled: true, WorkerCount: 1, TransferMode: store.TransferShared})
	e.sched = &Scheduler{Store: st, Registry: plugin.NewRegistry(), Log: log, VisibilityWait: wait}
	return e
}

// job enqueues and claims a new job; it returns the job and its output path.
func (e *placedEnv) job(t *testing.T) (*store.Job, string) {
	t.Helper()
	e.n++
	name := "ep" + string(rune('a'+e.n))
	os.WriteFile(filepath.Join(e.src, name+".mkv"), []byte("source"), 0o644)
	j := &store.Job{SourcePath: filepath.Join(e.src, name+".mkv"), RelPath: name + ".mkv", PluginID: "x", Size: 6}
	if _, err := e.st.EnqueueJob(e.ctx, j); err != nil {
		t.Fatal(err)
	}
	c, err := e.st.ClaimJob(e.ctx, store.ClaimParams{NodeID: "n1", NodeName: "DESKTOP-G2GGGO5", WorkerID: "w1", PluginIDs: []string{"x"}, AllowHighRes: true, LeaseSeconds: 60})
	if err != nil || c == nil {
		t.Fatalf("claim: %v", err)
	}
	return c, filepath.Join(e.dst, name+".mkv")
}

func (e *placedEnv) node(t *testing.T) *store.Node {
	t.Helper()
	n, err := e.st.GetNode(e.ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *placedEnv) place(j *store.Job, path string, size int64) error {
	return e.sched.FinalizePlaced(e.ctx, "n1", j.ID, Produced{Primary: Artifact{Path: path, Size: size}, Note: "ok"})
}

func events(t *testing.T, e *placedEnv, id int64) string {
	t.Helper()
	evs, err := e.st.ListJobEvents(e.ctx, id, 500)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, ev := range evs {
		b.WriteString(ev.Message + "\n")
	}
	return b.String()
}

// (a) The file is there: accepted on the first stat, no waiting.
func TestPlacedImmediateSuccess(t *testing.T) {
	e := newPlacedEnv(t, 3*time.Second)
	j, out := e.job(t)
	os.WriteFile(out, []byte("encoded"), 0o644)
	start := time.Now()
	if err := e.place(j, out, 7); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("fast path took %s", d)
	}
	if ev := events(t, e, j.ID); strings.Contains(ev, "became visible") {
		t.Fatalf("no lag event expected:\n%s", ev)
	}
}

// (b) The file appears (or reaches its full size) shortly after the report.
func TestPlacedTransientLagResolves(t *testing.T) {
	e := newPlacedEnv(t, 3*time.Second)
	j, out := e.job(t)
	go func() {
		time.Sleep(400 * time.Millisecond)
		os.WriteFile(out, []byte("encoded"), 0o644)
	}()
	if err := e.place(j, out, 7); err != nil {
		t.Fatalf("transient ENOENT should resolve: %v", err)
	}
	if ev := events(t, e, j.ID); !strings.Contains(ev, "became visible on the main server after") {
		t.Fatalf("expected lag event:\n%s", ev)
	}
	got, _ := e.st.GetJob(e.ctx, j.ID)
	if got.Status != "completed" {
		t.Fatalf("job %s", got.Status)
	}

	// Visible but still short (SMB metadata lag): wait for the reported size.
	j2, out2 := e.job(t)
	os.WriteFile(out2, []byte("enc"), 0o644)
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.WriteFile(out2, []byte("encoded"), 0o644)
	}()
	if err := e.place(j2, out2, 7); err != nil {
		t.Fatalf("short file should settle: %v", err)
	}
}

// (c) Still missing after the wait: ErrOutputNotVisible (422), counted, and
// the node is paused after 2 consecutive failures. (d) A success resets the
// counter; a manual resume clears the pause.
func TestPlacedPersistentMissingPausesNode(t *testing.T) {
	e := newPlacedEnv(t, 600*time.Millisecond)

	j1, out1 := e.job(t)
	start := time.Now()
	err := e.place(j1, out1, 7)
	if !errors.Is(err, ErrOutputNotVisible) {
		t.Fatalf("expected ErrOutputNotVisible, got %v", err)
	}
	if d := time.Since(start); d < 500*time.Millisecond || d > 2*time.Second {
		t.Fatalf("retry window %s, want about 600ms", d)
	}
	for _, want := range []string{"still cannot see it", "after waiting", "unstable", "consecutive failure 1 of 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if n := e.node(t); n.DeliveryFailures != 1 || !n.WorkersEnabled {
		t.Fatalf("after 1 failure: %+v", n)
	}

	// A successful delivery in between resets the count.
	jOK, outOK := e.job(t)
	os.WriteFile(outOK, []byte("ok"), 0o644)
	if err := e.place(jOK, outOK, 2); err != nil {
		t.Fatal(err)
	}
	if n := e.node(t); n.DeliveryFailures != 0 {
		t.Fatalf("success should reset the counter: %+v", n)
	}

	// Two consecutive failures pause the node.
	for i := 1; i <= 2; i++ {
		j, out := e.job(t)
		err := e.place(j, out, 7)
		if !errors.Is(err, ErrOutputNotVisible) {
			t.Fatalf("failure %d: %v", i, err)
		}
		if i == 2 && !strings.Contains(err.Error(), "has been paused") {
			t.Fatalf("second failure should announce the pause: %v", err)
		}
	}
	n := e.node(t)
	if n.WorkersEnabled || n.DeliveryFailures != 2 || !strings.Contains(n.PausedReason, "Paused automatically after 2 consecutive") || n.PausedTS == 0 {
		t.Fatalf("node should be paused with a reason: %+v", n)
	}
	if !strings.Contains(n.PausedReason, "macOS") {
		t.Fatalf("reason should carry the macOS SMB note: %s", n.PausedReason)
	}

	// Manual resume clears the pause and the counter.
	on := true
	if err := e.st.UpdateNode(e.ctx, "n1", store.NodeUpdate{WorkersEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	if n := e.node(t); !n.WorkersEnabled || n.DeliveryFailures != 0 || n.PausedReason != "" || n.PausedTS != 0 {
		t.Fatalf("resume should clear pause state: %+v", n)
	}
}

// Path mismatches are configuration errors, not visibility lag: rejected
// immediately and not counted towards the pause.
func TestPlacedWrongPathNotCounted(t *testing.T) {
	e := newPlacedEnv(t, 3*time.Second)
	j, _ := e.job(t)
	start := time.Now()
	err := e.place(j, "/etc/passwd", 0)
	if err == nil || errors.Is(err, ErrOutputNotVisible) || !strings.Contains(err.Error(), "belongs at") {
		t.Fatalf("expected immediate path error, got %v", err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("path mismatch should not wait")
	}
	if n := e.node(t); n.DeliveryFailures != 0 {
		t.Fatalf("path mismatch must not count: %+v", n)
	}
}

func TestPlacedPauseDisabled(t *testing.T) {
	e := newPlacedEnv(t, -1)
	e.sched.PauseAfterDeliveryFailures = -1
	for i := 0; i < 3; i++ {
		j, out := e.job(t)
		if err := e.place(j, out, 0); !errors.Is(err, ErrOutputNotVisible) {
			t.Fatal(err)
		}
	}
	if n := e.node(t); !n.WorkersEnabled || n.DeliveryFailures != 3 {
		t.Fatalf("pause disabled: %+v", n)
	}
}

func TestAwaitVisibleCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := awaitVisible(ctx, filepath.Join(t.TempDir(), "never"), 0, 10*time.Second)
	if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Fatalf("cancel should stop the wait promptly: %v after %s", err, time.Since(start))
	}
}
