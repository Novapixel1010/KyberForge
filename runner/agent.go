package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/store"
)

// Coordinator is how a node's agent talks to the scheduler — in-process for
// the local node, over HTTP for remote nodes.
type Coordinator interface {
	Heartbeat(ctx context.Context, hb Heartbeat) (*NodeConfig, error)
	Claim(ctx context.Context, workerID string) (*Assignment, error)
	Progress(ctx context.Context, jobID int64, p ProgressReport) (cancel bool, err error)
	// FetchSource makes the input available locally and returns its path.
	FetchSource(ctx context.Context, a *Assignment, dir string, r plugin.Reporter) (string, error)
	// Deliver hands the result back for moving into the output library.
	Deliver(ctx context.Context, a *Assignment, res *plugin.Result, r plugin.Reporter) error
	Fail(ctx context.Context, jobID int64, r FailReport) error
}

// Agent runs a pool of workers on one node.
type Agent struct {
	Coord    Coordinator
	Registry *plugin.Registry
	CacheDir string
	Version  string
	Log      *slog.Logger
	// Sync, when set (remote nodes), mirrors repository plugins from the coordinator.
	Sync *plugins.NodeSync

	hw      store.Hardware
	mu      sync.Mutex
	cfg     NodeConfig
	workers map[int]chan struct{} // worker index → stop channel
	nextID  int
	active  atomic.Int32
	wg      sync.WaitGroup
	// mountsBad stops workers claiming jobs while shared mounts are broken.
	mountsBad atomic.Bool
}

// Run heartbeats and reconciles the worker pool until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	a.workers = map[int]chan struct{}{}
	if err := os.MkdirAll(a.CacheDir, 0o755); err != nil {
		return fmt.Errorf("create cache dir %s: %w", a.CacheDir, err)
	}
	a.cleanStaleWorkDirs()
	if a.Sync != nil {
		a.Sync.LoadLocal()
	}
	a.hw = DetectHardware(ctx, a.Registry)
	a.Log.Info("node hardware detected", "cpus", a.hw.CPUs, "render_devices", a.hw.RenderDevices, "nvidia", a.hw.NvidiaGPUs,
		"hw_encoders", a.hw.HWEncoders, "plugins", a.hw.Plugins, "ffmpeg", a.hw.FFmpegVersion)
	started := true
	failures := 0
	hwSent := time.Time{}
	for {
		hb := Heartbeat{ActiveWorkers: int(a.active.Load()), Version: a.Version, Started: started}
		// Plugin set can change at runtime (installs on the coordinator, node sync).
		ids, versions := SupportedPlugins(a.Registry, a.hw.Binaries)
		var perrs map[string]string
		if a.Sync != nil {
			perrs = a.Sync.Errors()
		}
		if fmt.Sprint(ids, versions, perrs) != fmt.Sprint(a.hw.Plugins, a.hw.PluginVersions, a.hw.PluginErrors) {
			a.hw.Plugins, a.hw.PluginVersions, a.hw.PluginErrors = ids, versions, perrs
			hwSent = time.Time{}
		}
		if time.Since(hwSent) > time.Minute {
			hw := a.hw
			hb.Hardware = &hw
		}
		cfg, err := a.Coord.Heartbeat(ctx, hb)
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, ErrUnauthorized):
			a.Log.Error("coordinator rejected this node; stopping workers", "err", err)
			a.reconcile(ctx, NodeConfig{})
			a.wg.Wait()
			return err
		case err != nil:
			failures++
			if failures == 1 || failures%12 == 0 {
				a.Log.Warn("heartbeat failed; running jobs keep going and will retry", "err", err, "consecutive_failures", failures)
			}
		default:
			if failures > 0 {
				a.Log.Info("heartbeat restored", "after_failures", failures)
			}
			failures = 0
			started = false
			if hb.Hardware != nil {
				hwSent = time.Now()
			}
			if a.checkMounts(*cfg) {
				hwSent = time.Time{} // report the new mount status right away
			}
			if a.Sync != nil && a.Sync.Apply(ctx, cfg.Plugins) {
				hwSent = time.Time{} // report new plugin versions right away
				a.reconcile(ctx, *cfg)
				continue
			}
			a.reconcile(ctx, *cfg)
		}
		select {
		case <-ctx.Done():
			a.Log.Info("agent stopping; waiting for workers")
			a.wg.Wait()
			return nil
		case <-time.After(5 * time.Second):
		}
	}
}

// checkMounts verifies, in shared transfer mode, that this node sees the
// library at the coordinator's container paths. It re-checks every minute or
// when the configuration changes and returns true if the result changed.
func (a *Agent) checkMounts(cfg NodeConfig) bool {
	if a.Sync == nil { // the built-in node always uses the library directly
		return false
	}
	if cfg.TransferMode != store.TransferShared {
		changed := a.hw.Mounts != nil
		a.hw.Mounts = nil
		a.mountsBad.Store(false)
		return changed
	}
	prev := a.hw.Mounts
	// Re-check every minute, or sooner while failing so a fixed mapping is picked up quickly.
	interval := time.Minute
	if prev != nil && !prev.OK() {
		interval = 15 * time.Second
	}
	if prev != nil && prev.SourceDir == cfg.SourceDir && prev.DestDir == cfg.DestDir && time.Since(time.Unix(prev.CheckedTS, 0)) < interval {
		return false
	}
	m := &store.MountCheck{SourceDir: cfg.SourceDir, DestDir: cfg.DestDir, CheckedTS: time.Now().Unix()}
	var problems []string
	// identity proves the directory is the main server's storage, not an empty
	// folder that merely exists in this container at the same path.
	identity := func(dir, want string) string {
		if want == "" {
			return ""
		}
		b, err := os.ReadFile(filepath.Join(dir, MarkerFile))
		if err != nil || strings.TrimSpace(string(b)) != want {
			return fmt.Sprintf("%s exists but is not the main server's library (no matching %s) — likely an unmapped empty folder", dir, MarkerFile)
		}
		return ""
	}
	if fi, err := os.Stat(cfg.SourceDir); err != nil || !fi.IsDir() {
		problems = append(problems, fmt.Sprintf("source %s not found on this node", cfg.SourceDir))
	} else if msg := identity(cfg.SourceDir, cfg.SourceMarker); msg != "" {
		problems = append(problems, "source "+msg)
	} else {
		m.SourceOK = true
	}
	dest := cfg.DestDir
	destMarker := cfg.DestMarker
	if dest == "" {
		dest, destMarker = cfg.SourceDir, cfg.SourceMarker // outputs go next to the sources
	}
	if fi, err := os.Stat(dest); err != nil || !fi.IsDir() {
		problems = append(problems, fmt.Sprintf("destination %s not found on this node", dest))
	} else if msg := identity(dest, destMarker); msg != "" {
		problems = append(problems, "destination "+msg)
	} else {
		m.DestOK = true
		// The write test touches the share, so it runs on the first check,
		// after a path change or failure, and then every 10 minutes; the
		// read-only checks above still run every minute.
		if prev != nil && prev.OK() && prev.DestDir == cfg.DestDir && prev.SourceDir == cfg.SourceDir &&
			time.Since(time.Unix(prev.WriteCheckedTS, 0)) < 10*time.Minute {
			m.DestWritable, m.WriteCheckedTS = true, prev.WriteCheckedTS
		} else if err := ProbeWritable(dest, NodeWriteProbe); err != nil {
			problems = append(problems, fmt.Sprintf("destination %s is not writable: %v", dest, err))
		} else {
			m.DestWritable, m.WriteCheckedTS = true, time.Now().Unix()
		}
	}
	if len(problems) > 0 {
		m.Error = strings.Join(problems, "; ") + "."
	}
	changed := prev == nil || prev.OK() != m.OK() || prev.Error != m.Error || prev.SourceDir != m.SourceDir || prev.DestDir != m.DestDir
	if changed {
		if m.OK() {
			a.Log.Info("shared mounts verified", "source", m.SourceDir, "dest", dest)
		} else {
			a.Log.Error("shared mount check failed; this node will not claim jobs until fixed", "err", m.Error)
		}
	}
	a.hw.Mounts = m
	a.mountsBad.Store(!m.OK())
	return changed
}

func (a *Agent) cleanStaleWorkDirs() {
	m, _ := filepath.Glob(filepath.Join(a.CacheDir, "job-*"))
	for _, d := range m {
		if err := os.RemoveAll(d); err == nil {
			a.Log.Info("removed stale work directory", "dir", d)
		}
	}
}

func (a *Agent) reconcile(ctx context.Context, cfg NodeConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cfg.WorkersEnabled != a.cfg.WorkersEnabled || cfg.WorkerCount != a.cfg.WorkerCount {
		a.Log.Info("worker configuration", "enabled", cfg.WorkersEnabled, "count", cfg.WorkerCount)
	}
	a.cfg = cfg
	want := 0
	if cfg.WorkersEnabled {
		want = cfg.WorkerCount
	}
	for len(a.workers) < want {
		a.nextID++
		stop := make(chan struct{})
		a.workers[a.nextID] = stop
		a.wg.Add(1)
		go a.worker(ctx, a.nextID, stop)
	}
	for id, stop := range a.workers {
		if len(a.workers) <= want {
			break
		}
		close(stop) // worker exits after its current job
		delete(a.workers, id)
	}
}

func (a *Agent) worker(ctx context.Context, idx int, stop chan struct{}) {
	defer a.wg.Done()
	a.mu.Lock()
	wid := fmt.Sprintf("w%d", idx)
	a.mu.Unlock()
	log := a.Log.With("worker", wid)
	log.Info("worker started")
	defer log.Info("worker stopped")
	idle := 2 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		default:
		}
		var as *Assignment
		var err error
		if !a.mountsBad.Load() {
			as, err = a.Coord.Claim(ctx, wid)
		}
		if err != nil && ctx.Err() == nil {
			log.Warn("claim failed", "err", err)
		}
		if as == nil {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-time.After(idle):
			}
			continue
		}
		a.active.Add(1)
		a.runJob(ctx, log, as)
		a.active.Add(-1)
	}
}

// reporter implements plugin.Reporter and periodically flushes to the coordinator,
// which doubles as the lease heartbeat.
type reporter struct {
	mu       sync.Mutex
	stage    string
	progress float64
	logs     []LogLine
	dirty    bool

	cancelled  atomic.Bool
	leaseLost  atomic.Bool
	delivering atomic.Bool // result hand-off in progress; the job may complete under us
}

func (r *reporter) Stage(s string) {
	r.mu.Lock()
	if r.stage != s {
		r.stage, r.progress, r.dirty = s, 0, true
	}
	r.mu.Unlock()
}

func (r *reporter) Progress(f float64) {
	r.mu.Lock()
	if math.Abs(f-r.progress) >= 0.001 || f == 1 {
		r.progress, r.dirty = f, true
	}
	r.mu.Unlock()
}

func (r *reporter) Log(level, msg string) {
	r.mu.Lock()
	r.logs = append(r.logs, LogLine{Level: level, Message: msg})
	r.dirty = true
	r.mu.Unlock()
}

func (r *reporter) snapshot(force bool) (ProgressReport, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.dirty && !force {
		return ProgressReport{}, false
	}
	p := ProgressReport{Stage: r.stage, Progress: r.progress, Logs: r.logs}
	r.logs, r.dirty = nil, false
	return p, true
}

func (a *Agent) runJob(ctx context.Context, log *slog.Logger, as *Assignment) {
	log = log.With("job", as.JobID, "plugin", as.PluginID, "file", as.RelPath)
	log.Info("job started", "attempt", as.Attempt, "max_attempts", as.MaxAttempts)
	start := time.Now()
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	rep := &reporter{stage: "starting", dirty: true}

	// Flush loop: progress every second when changed, heartbeat every 10s regardless.
	flushDone := make(chan struct{})
	flush := func(force bool) {
		p, ok := rep.snapshot(force)
		if !ok {
			return
		}
		fctx, fcancel := context.WithTimeout(ctx, 15*time.Second)
		defer fcancel()
		c, err := a.Coord.Progress(fctx, as.JobID, p)
		switch {
		case rep.delivering.Load() && errors.Is(err, store.ErrLeaseLost):
			// Finalisation completed the job concurrently; Deliver reports the outcome.
		case errors.Is(err, store.ErrLeaseLost) || errors.Is(err, ErrUnauthorized):
			if !rep.leaseLost.Swap(true) {
				log.Warn("lease lost; aborting job", "err", err)
			}
			cancel()
		case err != nil:
			log.Warn("progress report failed", "err", err)
			rep.mu.Lock()
			rep.logs, rep.dirty = append(p.Logs, rep.logs...), true
			rep.mu.Unlock()
		case c:
			if !rep.cancelled.Swap(true) {
				log.Info("cancellation requested by user")
			}
			cancel()
		}
	}
	go func() {
		defer close(flushDone)
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		last := time.Now()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-tk.C:
				force := time.Since(last) > 10*time.Second
				flush(force)
				if force {
					last = time.Now()
				}
			}
		}
	}()

	res, err := a.execute(jobCtx, as, rep)
	cancel()
	<-flushDone
	if err == nil {
		log.Info("job completed", "took", time.Since(start).Round(time.Second), "note", res.Note)
		return
	}
	flush(false) // push remaining logs while we still hold the lease

	if rep.leaseLost.Load() {
		log.Warn("job abandoned: lease no longer held by this node")
		return
	}
	reportCtx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer rcancel()
	if rep.cancelled.Load() {
		_ = a.Coord.Fail(reportCtx, as.JobID, FailReport{Reason: "cancelled by user", Cancelled: true})
		log.Info("job cancelled", "after", time.Since(start).Round(time.Second))
		return
	}
	if ctx.Err() != nil {
		// Node shutting down: leave the lease to expire / be released on restart.
		log.Warn("node shutting down; job will be released for retry")
		return
	}
	fr := FailReport{Reason: err.Error()}
	var pe *plugin.Error
	if errors.As(err, &pe) {
		fr.LogTail = pe.LogTail
	}
	if ferr := a.Coord.Fail(reportCtx, as.JobID, fr); ferr != nil {
		log.Error("could not report failure", "err", ferr)
	}
	log.Error("job failed", "reason", fr.Reason, "after", time.Since(start).Round(time.Second))
}

func (a *Agent) execute(ctx context.Context, as *Assignment, rep *reporter) (*plugin.Result, error) {
	exe, ok := a.Registry.Get(as.PluginID)
	if !ok {
		return nil, fmt.Errorf("plugin %q is not available on this node", as.PluginID)
	}
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	work := filepath.Join(a.CacheDir, fmt.Sprintf("job-%d-%s", as.JobID, hex.EncodeToString(rb[:])))
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	defer os.RemoveAll(work)

	input, err := a.Coord.FetchSource(ctx, as, work, rep)
	if err != nil {
		return nil, fmt.Errorf("fetch source: %w", err)
	}
	task := &plugin.Task{
		JobID: as.JobID, InputPath: input, RelPath: as.RelPath, WorkDir: work, Probe: as.Probe,
		Config:   plugin.Resolve(exe.Manifest(), as.Config),
		Hardware: plugin.Hardware{RenderDevices: a.hw.RenderDevices, NvidiaGPUs: a.hw.NvidiaGPUs, HWEncoders: a.hw.HWEncoders},
	}
	res, err := exe.Execute(ctx, task, rep)
	if err != nil {
		return nil, err
	}
	if res.Skipped {
		rep.Log("info", "nothing to do: "+res.Note)
	} else if fi, err := os.Stat(res.OutputPath); err != nil || fi.Size() == 0 {
		return nil, fmt.Errorf("plugin reported success but output %q is missing or empty", res.OutputPath)
	} else {
		for _, e := range res.Extra {
			if fi, err := os.Stat(e.Path); err != nil || fi.Size() == 0 {
				return nil, fmt.Errorf("plugin reported success but its %s output %q is missing or empty", e.Role, e.Path)
			}
		}
	}
	// Push pending logs before the hand-off; the job may be completed by it.
	if p, ok := rep.snapshot(false); ok {
		if _, err := a.Coord.Progress(ctx, as.JobID, p); err != nil {
			return nil, fmt.Errorf("report progress before delivery: %w", err)
		}
	}
	rep.delivering.Store(true)
	if err := a.Coord.Deliver(ctx, as, res, rep); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("deliver result: %w", err)
	}
	return res, nil
}

// LocalCoordinator connects the coordinator's own node directly to the scheduler.
type LocalCoordinator struct {
	Sched  *Scheduler
	NodeID string
}

// Heartbeat implements Coordinator.
func (l *LocalCoordinator) Heartbeat(ctx context.Context, hb Heartbeat) (*NodeConfig, error) {
	return l.Sched.Heartbeat(ctx, l.NodeID, "local", hb)
}

// Claim implements Coordinator.
func (l *LocalCoordinator) Claim(ctx context.Context, workerID string) (*Assignment, error) {
	return l.Sched.Claim(ctx, l.NodeID, workerID)
}

// Progress implements Coordinator.
func (l *LocalCoordinator) Progress(ctx context.Context, jobID int64, p ProgressReport) (bool, error) {
	return l.Sched.Progress(ctx, l.NodeID, jobID, p)
}

// FetchSource implements Coordinator; local nodes read the library directly.
func (l *LocalCoordinator) FetchSource(ctx context.Context, a *Assignment, dir string, r plugin.Reporter) (string, error) {
	if _, err := os.Stat(a.SourcePath); err != nil {
		return "", fmt.Errorf("source file unavailable: %w", err)
	}
	return a.SourcePath, nil
}

// Deliver implements Coordinator.
func (l *LocalCoordinator) Deliver(ctx context.Context, a *Assignment, res *plugin.Result, r plugin.Reporter) error {
	r.Stage("moving")
	return l.Sched.Finalize(ctx, l.NodeID, a.JobID, ProducedFromResult(res))
}

// Fail implements Coordinator.
func (l *LocalCoordinator) Fail(ctx context.Context, jobID int64, r FailReport) error {
	return l.Sched.Fail(ctx, l.NodeID, jobID, r)
}
