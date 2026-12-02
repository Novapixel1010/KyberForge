package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/novapixel1010/kyberforge/internal/builder"
)

// BuildRunner runs kfbuild in-process when the host has a Go toolchain and the
// operator opted in (KF_BUILDER=local). Builds never touch the running
// binary: they write a new one that must be installed and restarted.
type BuildRunner struct {
	Enabled bool
	Reason  string // why building is unavailable
	CoreDir string // optional local checkout to build from
	OutDir  string
	Log     *slog.Logger

	mu      sync.Mutex
	runs    map[string]*BuildRun
	order   []string
	current *BuildRun
}

// NewBuildRunner checks whether local builds are possible.
func NewBuildRunner(mode, coreDir, outDir string, log *slog.Logger) *BuildRunner {
	b := &BuildRunner{CoreDir: coreDir, OutDir: outDir, Log: log, runs: map[string]*BuildRun{}}
	switch {
	case mode != "local":
		b.Reason = "In-app builds are disabled. Use the generated commands, or set KF_BUILDER=local on a host with Go 1.24+ to build from this page."
	default:
		if _, err := exec.LookPath("go"); err != nil {
			b.Reason = "KF_BUILDER=local is set but no Go toolchain was found on PATH; install Go 1.24+ or use the generated commands."
		} else {
			b.Enabled = true
		}
	}
	return b
}

// BuildRunInfo is the serialisable state of a build.
type BuildRunInfo struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"` // running | succeeded | failed | cancelled
	ExitCode   int      `json:"exit_code"`
	Error      string   `json:"error,omitempty"`
	Output     string   `json:"output,omitempty"`
	Modules    []string `json:"modules"`
	Command    string   `json:"command"`
	StartedTS  int64    `json:"started_ts"`
	FinishedTS int64    `json:"finished_ts"`
}

// BuildRun is one build with its live log.
type BuildRun struct {
	BuildRunInfo
	mu     sync.Mutex
	lines  []string
	buf    []byte
	cancel context.CancelFunc
}

// Write implements io.Writer, splitting output into lines.
func (r *BuildRun) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	for {
		i := bytes.IndexByte(r.buf, '\n')
		if i < 0 {
			break
		}
		r.lines = append(r.lines, string(r.buf[:i]))
		r.buf = r.buf[i+1:]
	}
	if len(r.lines) > 20000 {
		r.lines = r.lines[len(r.lines)-20000:]
	}
	return len(p), nil
}

func (r *BuildRun) logf(format string, a ...any) { fmt.Fprintf(r, format+"\n", a...) }

// Snapshot returns a copy with log lines from index since.
func (r *BuildRun) Snapshot(since int) (BuildRunInfo, []string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := r.BuildRunInfo
	lines := r.lines
	if r.Status != "running" && len(r.buf) > 0 {
		lines = append(lines, string(r.buf))
	}
	if since < 0 || since > len(lines) {
		since = 0
	}
	return cp, append([]string(nil), lines[since:]...), len(lines)
}

// Start begins a build. Only one build runs at a time.
func (b *BuildRunner) Start(spec builder.Spec, command string) (*BuildRun, error) {
	if !b.Enabled {
		return nil, errors.New(b.Reason)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current != nil && b.current.Status == "running" {
		return nil, fmt.Errorf("build %s is still running", b.current.ID)
	}
	if err := os.MkdirAll(b.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("create build output directory: %w", err)
	}
	id := time.Now().UTC().Format("20060102-150405")
	if spec.CoreDir == "" {
		spec.CoreDir = b.CoreDir
	}
	spec.Output = filepath.Join(b.OutDir, "kyberforge-"+id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	run := &BuildRun{BuildRunInfo: BuildRunInfo{ID: id, Status: "running", Modules: []string{}, Command: command, StartedTS: time.Now().Unix()}, cancel: cancel}
	for _, m := range spec.Modules {
		run.Modules = append(run.Modules, m.String())
	}
	b.runs[id], b.current = run, run
	b.order = append(b.order, id)
	if len(b.order) > 10 {
		delete(b.runs, b.order[0])
		b.order = b.order[1:]
	}
	b.Log.Info("build started", "id", id, "modules", run.Modules, "output", spec.Output)
	go func() {
		defer cancel()
		err := builder.Build(ctx, spec, run)
		run.mu.Lock()
		run.FinishedTS = time.Now().Unix()
		switch {
		case err == nil:
			run.Status, run.Output = "succeeded", spec.Output
		case errors.Is(ctx.Err(), context.Canceled):
			run.Status, run.ExitCode, run.Error = "cancelled", 130, "build cancelled"
		default:
			run.Status, run.ExitCode, run.Error = "failed", 1, err.Error()
		}
		run.mu.Unlock()
		if err == nil {
			run.logf("==> exit status 0 — new binary at %s", spec.Output)
			run.logf("==> nothing has changed yet: replace the KyberForge binary (or image) with it and restart the service.")
			b.Log.Info("build succeeded", "id", id, "output", spec.Output)
		} else {
			run.logf("==> BUILD FAILED (exit status %d): %v", run.ExitCode, err)
			b.Log.Error("build failed", "id", id, "err", err)
		}
	}()
	return run, nil
}

// Get returns a run by id.
func (b *BuildRunner) Get(id string) (*BuildRun, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.runs[id]
	return r, ok
}

// Current returns the latest run, if any.
func (b *BuildRunner) Current() *BuildRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.current
}

// Cancel stops a running build.
func (b *BuildRunner) Cancel(id string) error {
	r, ok := b.Get(id)
	if !ok {
		return errors.New("no such build")
	}
	r.cancel()
	return nil
}
