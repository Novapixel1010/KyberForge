package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/store"
)

// Scheduler is the coordinator-side queue: it hands out leases, records
// progress, finalises results and recovers jobs from vanished nodes.
type Scheduler struct {
	Store    *store.Store
	Registry *plugin.Registry
	Log      *slog.Logger
	CacheDir string
	// OnChange is called after any state change visible in the UI.
	OnChange func()
	// DesiredPlugins returns repository packages nodes must sync.
	DesiredPlugins func(ctx context.Context) []plugins.Sync

	wasOnline map[string]bool
}

func (s *Scheduler) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}

// event records a job event and mirrors it to the structured log.
func (s *Scheduler) event(ctx context.Context, jobID int64, level, nodeID, msg string, attrs ...any) {
	if err := s.Store.AddJobEvent(ctx, jobID, level, nodeID, msg); err != nil {
		s.Log.Error("record job event", "job", jobID, "err", err)
	}
	attrs = append([]any{"job", jobID, "node", nodeID}, attrs...)
	switch level {
	case "error":
		s.Log.Error(msg, attrs...)
	case "warn":
		s.Log.Warn(msg, attrs...)
	default:
		s.Log.Info(msg, attrs...)
	}
}

// EnsureDefaults installs default plugins on first start.
func (s *Scheduler) EnsureDefaults(ctx context.Context) error {
	states, err := s.Store.ListPluginStates(ctx)
	if err != nil {
		return err
	}
	for i, e := range s.Registry.All() {
		m := e.Manifest()
		if st, ok := states[m.ID]; ok {
			// Compiled in == installed. Older databases may have it marked
			// uninstalled; keep the user's enabled choice.
			if !st.Installed {
				st.Installed = true
				if err := s.Store.SavePluginState(ctx, st); err != nil {
					return err
				}
				s.Log.Info("compiled plugin module marked installed (enable it in Settings → Plugins)", "plugin", m.ID, "enabled", st.Enabled)
			}
			continue
		}
		// Every compiled module is in the binary because the build selected it,
		// so it starts installed and enabled the first time it appears.
		st := &store.PluginState{ID: m.ID, Installed: true, Enabled: true, Priority: 100 + i*10, Config: map[string]any{}}
		s.Log.Info("new compiled plugin module enabled", "plugin", m.ID, "default", m.Default)
		if err := s.Store.SavePluginState(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// ActivePlugin is an installed+enabled plugin with its resolved config.
type ActivePlugin struct {
	Exec     plugin.Executor
	Config   plugin.Config
	Priority int
}

// ActivePlugins returns enabled plugins ordered by priority.
func (s *Scheduler) ActivePlugins(ctx context.Context) ([]ActivePlugin, error) {
	states, err := s.Store.ListPluginStates(ctx)
	if err != nil {
		return nil, err
	}
	var out []ActivePlugin
	for id, st := range states {
		if !st.Installed || !st.Enabled {
			continue
		}
		e, ok := s.Registry.Get(id)
		if !ok {
			continue
		}
		out = append(out, ActivePlugin{Exec: e, Config: plugin.Resolve(e.Manifest(), st.Config), Priority: st.Priority})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Priority < out[j].Priority })
	return out, nil
}

// Heartbeat records node liveness and returns its desired configuration.
func (s *Scheduler) Heartbeat(ctx context.Context, nodeID, address string, hb Heartbeat) (*NodeConfig, error) {
	n, err := s.Store.GetNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !n.Online {
		s.Log.Info("node online", "node", n.Name, "id", n.ID, "address", address)
	}
	if err := s.Store.TouchNode(ctx, nodeID, hb.Hardware, hb.Version, address, hb.ActiveWorkers); err != nil {
		return nil, err
	}
	if !n.IsLocal {
		_ = s.Store.MarkNodeVerified(ctx, nodeID)
	}
	if hb.Started {
		released, err := s.Store.ReleaseNodeJobs(ctx, nodeID, "node restarted while holding the job")
		if err != nil {
			return nil, err
		}
		s.logReleased(ctx, released)
	}
	s.changed()
	cfg := &NodeConfig{NodeID: n.ID, NodeName: n.Name, WorkersEnabled: n.WorkersEnabled, WorkerCount: n.WorkerCount, Plugins: []plugins.Sync{},
		TransferMode: n.TransferMode}
	if lib, err := s.Store.Library(ctx); err == nil {
		cfg.SourceDir, cfg.DestDir = lib.SourceDir, lib.DestDir
		if n.TransferMode == store.TransferShared {
			cfg.SourceMarker = s.libraryMarker(ctx, lib.SourceDir)
			cfg.DestMarker = s.libraryMarker(ctx, lib.DestDir)
		}
	}
	if s.DesiredPlugins != nil {
		cfg.Plugins = s.DesiredPlugins(ctx)
	}
	return cfg, nil
}

// Claim leases the next eligible job for a worker on nodeID.
func (s *Scheduler) Claim(ctx context.Context, nodeID, workerID string) (*Assignment, error) {
	n, err := s.Store.GetNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !n.WorkersEnabled {
		return nil, nil
	}
	// A shared-mode node that reported it cannot see the library must not take
	// jobs it would only fail; the dashboard explains why it is idle.
	if !n.IsLocal && n.TransferMode == store.TransferShared && n.Hardware.Mounts != nil && !n.Hardware.Mounts.OK() {
		return nil, nil
	}
	active, err := s.ActivePlugins(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	cfgs := map[string]plugin.Config{}
	for _, ap := range active {
		m := ap.Exec.Manifest()
		id := m.ID
		// Repository packages must be synced to the node at the installed version.
		if _, isPkg := ap.Exec.(*plugins.External); isPkg && n.Hardware.PluginVersions[id] != m.Version {
			continue
		}
		if has(n.Hardware.Plugins, id) {
			ids = append(ids, id)
			cfgs[id] = ap.Config
		}
	}
	lib, err := s.Store.Library(ctx)
	if err != nil {
		return nil, err
	}
	j, err := s.Store.ClaimJob(ctx, store.ClaimParams{
		NodeID: n.ID, NodeName: n.Name, WorkerID: workerID, PluginIDs: ids,
		AllowHighRes: lib.HighResNodes.NodeMayClaimHighRes(n.ID), LeaseSeconds: LeaseSeconds,
	})
	if err != nil || j == nil {
		return nil, err
	}
	s.event(ctx, j.ID, "info", n.ID, fmt.Sprintf("claimed by %s/%s (attempt %d/%d)", n.Name, workerID, j.Attempts, j.MaxAttempts))
	a := &Assignment{JobID: j.ID, SourcePath: j.SourcePath, RelPath: j.RelPath, PluginID: j.PluginID, Config: cfgs[j.PluginID],
		TransferMode: n.TransferMode, DestDir: destDirFor(lib, j),
		Size: j.Size, Attempt: j.Attempts, MaxAttempts: j.MaxAttempts}
	if f, err := s.Store.GetFileByPath(ctx, j.SourcePath); err == nil && f.Probe != "" {
		var info probe.Info
		if json.Unmarshal([]byte(f.Probe), &info) == nil {
			a.Probe = &info
		}
	}
	s.changed()
	return a, nil
}

// Progress records a worker's progress report and returns whether to cancel.
func (s *Scheduler) Progress(ctx context.Context, nodeID string, jobID int64, p ProgressReport) (bool, error) {
	for _, l := range p.Logs {
		s.event(ctx, jobID, l.Level, nodeID, l.Message)
	}
	cancel, err := s.Store.UpdateProgress(ctx, jobID, nodeID, store.ProgressUpdate{Stage: p.Stage, Progress: p.Progress}, LeaseSeconds)
	if err == nil {
		s.changed()
	}
	return cancel, err
}

// Fail records a failed or cancelled job with its reason.
func (s *Scheduler) Fail(ctx context.Context, nodeID string, jobID int64, r FailReport) error {
	j, err := s.Store.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	if err := s.Store.FailJob(ctx, jobID, nodeID, r.Reason, r.LogTail, r.Cancelled); err != nil {
		return err
	}
	if r.Cancelled {
		s.event(ctx, jobID, "warn", nodeID, "cancelled: "+r.Reason)
	} else {
		s.event(ctx, jobID, "error", nodeID, "failed: "+r.Reason, "file", j.SourcePath)
		_ = s.Store.SetFileStatus(ctx, j.FileID, "failed", r.Reason)
	}
	s.changed()
	return nil
}

// destDirFor is the directory a job's output goes to.
func destDirFor(lib store.LibrarySettings, j *store.Job) string {
	if lib.DestDir == "" {
		return filepath.Dir(j.SourcePath)
	}
	return filepath.Join(lib.DestDir, filepath.Dir(j.RelPath))
}

// destFor validates outputName and returns the full destination path.
func destFor(lib store.LibrarySettings, j *store.Job, outputName string) (string, error) {
	if outputName == "" {
		outputName = filepath.Base(j.RelPath)
	}
	if strings.ContainsAny(outputName, `/\`) || outputName == "." || outputName == ".." {
		return "", fmt.Errorf("invalid output name %q", outputName)
	}
	dest := filepath.Join(destDirFor(lib, j), outputName)
	if lib.DestDir != "" && !strings.HasPrefix(filepath.Clean(dest), filepath.Clean(lib.DestDir)) {
		return "", fmt.Errorf("destination %q escapes library output directory", dest)
	}
	return dest, nil
}

// leasedJob returns the job if nodeID currently holds its lease.
func (s *Scheduler) leasedJob(ctx context.Context, nodeID string, jobID int64) (*store.Job, error) {
	j, err := s.Store.GetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if j.Status != store.JobRunning || j.NodeID != nodeID {
		return nil, store.ErrLeaseLost
	}
	return j, nil
}

func (s *Scheduler) completeSkipped(ctx context.Context, j *store.Job, nodeID, note string) error {
	if err := s.Store.CompleteJob(ctx, j.ID, nodeID, "", 0, note); err != nil {
		return err
	}
	_ = s.Store.SetFileStatus(ctx, j.FileID, "done", note)
	s.event(ctx, j.ID, "info", nodeID, "skipped: "+note)
	s.changed()
	return nil
}

// Finalize moves a produced file into the destination library and completes the job.
// producedPath is a path on the coordinator's filesystem (local cache or upload).
func (s *Scheduler) Finalize(ctx context.Context, nodeID string, jobID int64, producedPath, outputName, note string, skipped bool) error {
	j, err := s.leasedJob(ctx, nodeID, jobID)
	if err != nil {
		return err
	}
	if skipped {
		return s.completeSkipped(ctx, j, nodeID, note)
	}
	lib, err := s.Store.Library(ctx)
	if err != nil {
		return err
	}
	dest, err := destFor(lib, j, outputName)
	if err != nil {
		return err
	}
	_, _ = s.Store.UpdateProgress(ctx, jobID, nodeID, store.ProgressUpdate{Stage: "moving", Progress: 0}, LeaseSeconds)
	s.changed()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}
	if err := moveFile(producedPath, dest); err != nil {
		return fmt.Errorf("move %s → %s: %w", producedPath, dest, err)
	}
	s.event(ctx, jobID, "info", nodeID, "moved output to "+dest)
	return s.complete(ctx, j, lib, nodeID, dest, note)
}

// FinalizePlaced completes a job whose output a shared-mode node already wrote
// into the library itself. The coordinator must be able to see the file at the
// same path, which only holds if both sides map the same container paths.
func (s *Scheduler) FinalizePlaced(ctx context.Context, nodeID string, jobID int64, placedPath, note string, skipped bool) error {
	j, err := s.leasedJob(ctx, nodeID, jobID)
	if err != nil {
		return err
	}
	if skipped {
		return s.completeSkipped(ctx, j, nodeID, note)
	}
	lib, err := s.Store.Library(ctx)
	if err != nil {
		return err
	}
	want, err := destFor(lib, j, filepath.Base(placedPath))
	if err != nil {
		return err
	}
	if filepath.Clean(placedPath) != want {
		return fmt.Errorf("node reported output at %q but this job's output belongs at %q", placedPath, want)
	}
	if _, err := os.Stat(want); err != nil {
		return fmt.Errorf("the node wrote %s, but the main server cannot see that file (%v). In shared mode the container paths "+
			"(the right side of host:container volume mappings) must be identical on the main server and the node — "+
			"both must map their library to %s and %s", want, err, lib.SourceDir, lib.DestDir)
	}
	s.event(ctx, jobID, "info", nodeID, "node wrote output directly to "+want+" (shared mount)")
	return s.complete(ctx, j, lib, nodeID, want, note)
}

// complete records a finished output: size note, optional source deletion,
// job/file status, and loop protection for outputs inside the watch folder.
func (s *Scheduler) complete(ctx context.Context, j *store.Job, lib store.LibrarySettings, nodeID, dest, note string) error {
	st, err := os.Stat(dest)
	if err != nil {
		return err
	}
	if j.Size > 0 {
		delta := float64(st.Size()-j.Size) / float64(j.Size) * 100
		note = fmt.Sprintf("%s · %s → %s (%+.0f%%)", note, humanBytes(j.Size), humanBytes(st.Size()), delta)
	}
	if lib.DeleteSource && filepath.Clean(dest) != filepath.Clean(j.SourcePath) {
		if err := os.Remove(j.SourcePath); err != nil {
			s.event(ctx, j.ID, "warn", nodeID, "could not delete source: "+err.Error())
		} else {
			s.event(ctx, j.ID, "info", nodeID, "deleted source "+j.SourcePath)
		}
	}
	if err := s.Store.CompleteJob(ctx, j.ID, nodeID, dest, st.Size(), note); err != nil {
		return err
	}
	_ = s.Store.SetFileStatus(ctx, j.FileID, "done", note)
	// If the output landed inside the watch folder, remember it as done so the
	// scanner doesn't pick it up again (avoids transcode loops).
	if lib.SourceDir != "" && strings.HasPrefix(filepath.Clean(dest), filepath.Clean(lib.SourceDir)+string(os.PathSeparator)) {
		_ = s.Store.UpsertFile(ctx, &store.LibraryFile{Path: dest, Size: st.Size(), MTime: st.ModTime().Unix(), Status: "done", Reason: "output of job " + fmt.Sprint(j.ID)})
	}
	s.event(ctx, j.ID, "info", nodeID, "completed: "+note)
	s.changed()
	return nil
}

// moveFile renames, falling back to copy+delete across filesystems. The copy
// goes to a temporary name first so a partial file never appears at dst.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		var le *os.LinkError
		if !errors.As(err, &le) {
			return err
		}
	}
	tmp := dst + ".kfpart"
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Remove(src)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (s *Scheduler) logReleased(ctx context.Context, rs []store.ReapResult) {
	for _, r := range rs {
		level := "warn"
		if !r.Requeued {
			level = "error"
			_ = s.Store.SetFileStatus(ctx, r.FileID, "failed", r.Reason)
		}
		action := "requeued"
		if !r.Requeued {
			action = "failed"
			if r.Job.CancelRequested {
				action = "cancelled"
			}
		}
		s.event(ctx, r.Job.ID, level, r.Job.NodeID, fmt.Sprintf("%s — job %s", r.Reason, action))
	}
	if len(rs) > 0 {
		s.changed()
	}
}

// ReleaseNode requeues jobs held by a node (used on unlink).
func (s *Scheduler) ReleaseNode(ctx context.Context, nodeID, why string) error {
	rs, err := s.Store.ReleaseNodeJobs(ctx, nodeID, why)
	s.logReleased(ctx, rs)
	return err
}

// libraryMarker ensures dir contains the library identity marker and returns
// its value, or "" if the directory is missing or not writable here.
func (s *Scheduler) libraryMarker(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	var id string
	if ok, _ := s.Store.GetJSON(ctx, "library_id", &id); !ok || id == "" {
		var b [12]byte
		_, _ = rand.Read(b[:])
		id = "kflib-" + hex.EncodeToString(b[:])
		_ = s.Store.SetJSON(ctx, "library_id", id)
	}
	p := filepath.Join(dir, MarkerFile)
	if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == id {
		return id
	}
	if err := os.WriteFile(p, []byte(id+"\n"), 0o644); err != nil {
		s.Log.Warn("cannot write library marker; shared-mode nodes will only get a presence check", "dir", dir, "err", err)
		return ""
	}
	return id
}

// Run executes the lease reaper and node liveness monitor until ctx is done.
func (s *Scheduler) Run(ctx context.Context) {
	s.wasOnline = map[string]bool{}
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rs, err := s.Store.ReapExpiredLeases(ctx)
		if err != nil {
			s.Log.Error("lease reaper", "err", err)
		}
		s.logReleased(ctx, rs)
		nodes, err := s.Store.ListNodes(ctx)
		if err != nil {
			continue
		}
		for _, n := range nodes {
			if prev, ok := s.wasOnline[n.ID]; ok && prev && !n.Online {
				s.Log.Warn("node offline: no heartbeat", "node", n.Name, "id", n.ID, "last_seen", time.Unix(n.LastSeenTS, 0).Format(time.RFC3339))
				s.changed()
			}
			s.wasOnline[n.ID] = n.Online
		}
		_ = s.Store.PrunePairings(ctx)
	}
}
