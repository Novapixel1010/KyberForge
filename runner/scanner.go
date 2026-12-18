package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/store"
)

// mediaExts are probed with ffprobe so resolution data is available.
var mediaExts = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".wmv": true, ".ts": true, ".m2ts": true,
	".mts": true, ".webm": true, ".flv": true, ".mpg": true, ".mpeg": true, ".vob": true, ".ogv": true, ".3gp": true,
	// audio (probed for duration so audio plugins can report progress)
	".mp3": true, ".flac": true, ".m4a": true, ".aac": true, ".ogg": true, ".opus": true, ".wav": true,
	".wma": true, ".aiff": true, ".aif": true, ".ape": true, ".wv": true,
}

// ScanResult summarises one library scan.
type ScanResult struct {
	StartedAt  time.Time `json:"started_at"`
	Duration   string    `json:"duration"`
	Scanned    int       `json:"scanned"`
	Unchanged  int       `json:"unchanged"`
	Settling   int       `json:"settling"`
	Queued     int       `json:"queued"`
	Filtered   int       `json:"filtered"`
	Ignored    int       `json:"ignored"`
	ProbeError int       `json:"probe_errors"`
	Error      string    `json:"error,omitempty"`
}

// Scanner walks the watch directory, probes media and enqueues jobs.
type Scanner struct {
	Sched *Scheduler
	Log   *slog.Logger

	mu      sync.Mutex
	running bool
	last    *ScanResult
	trigger chan struct{}
}

// Status returns whether a scan is running and the last result.
func (sc *Scanner) Status() (bool, *ScanResult) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.running, sc.last
}

// Trigger requests a scan as soon as possible.
func (sc *Scanner) Trigger() {
	select {
	case sc.trigger <- struct{}{}:
	default:
	}
}

// Run scans on the configured interval or when triggered.
func (sc *Scanner) Run(ctx context.Context) {
	sc.mu.Lock()
	if sc.trigger == nil {
		sc.trigger = make(chan struct{}, 1)
	}
	sc.mu.Unlock()
	var lastScan time.Time
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	first := time.After(3 * time.Second)
	for {
		manual := false
		select {
		case <-ctx.Done():
			return
		case <-sc.trigger:
			manual = true
		case <-first:
		case <-tick.C:
		}
		lib, err := sc.Sched.Store.Library(ctx)
		if err != nil {
			continue
		}
		due := lib.ScanIntervalMinutes > 0 && time.Since(lastScan) >= time.Duration(lib.ScanIntervalMinutes)*time.Minute
		if !manual && !due {
			continue
		}
		lastScan = time.Now()
		sc.Scan(ctx)
	}
}

// Scan performs a single library scan.
func (sc *Scanner) Scan(ctx context.Context) ScanResult {
	sc.mu.Lock()
	if sc.running {
		sc.mu.Unlock()
		return ScanResult{Error: "scan already in progress"}
	}
	sc.running = true
	sc.mu.Unlock()
	sc.Sched.changed()

	res := sc.scan(ctx)
	res.Duration = time.Since(res.StartedAt).Round(time.Millisecond).String()
	if res.Error != "" {
		sc.Log.Error("library scan failed", "err", res.Error)
	} else {
		sc.Log.Info("library scan complete", "scanned", res.Scanned, "queued", res.Queued, "filtered", res.Filtered,
			"ignored", res.Ignored, "unchanged", res.Unchanged, "settling", res.Settling, "probe_errors", res.ProbeError, "took", res.Duration)
	}
	sc.mu.Lock()
	sc.running = false
	sc.last = &res
	sc.mu.Unlock()
	sc.Sched.changed()
	return res
}

func (sc *Scanner) scan(ctx context.Context) ScanResult {
	res := ScanResult{StartedAt: time.Now()}
	st := sc.Sched.Store
	lib, err := st.Library(ctx)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if lib.SourceDir == "" {
		res.Error = "no source directory configured (Settings → Library)"
		return res
	}
	if fi, err := os.Stat(lib.SourceDir); err != nil || !fi.IsDir() {
		res.Error = fmt.Sprintf("source directory %q is not accessible: %v", lib.SourceDir, err)
		return res
	}
	plugins, err := sc.Sched.ActivePlugins(ctx)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if len(plugins) == 0 {
		res.Error = "no plugins are enabled (Settings → Plugins)"
		return res
	}
	minAge := time.Duration(lib.MinFileAgeSeconds) * time.Second
	destClean := filepath.Clean(lib.DestDir)
	sc.Log.Info("library scan started", "source", lib.SourceDir, "plugins", len(plugins), "resolution_filter", lib.ResolutionFilter.Enabled)

	walkErr := filepath.WalkDir(lib.SourceDir, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			sc.Log.Warn("scan: cannot read path", "path", path, "err", err)
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != lib.SourceDir && (strings.HasPrefix(name, ".") || (lib.DestDir != "" && filepath.Clean(path) == destClean)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".kfpart") || strings.HasSuffix(name, ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		res.Scanned++
		if minAge > 0 && time.Since(info.ModTime()) < minAge {
			res.Settling++ // still being written / copied; pick up next scan
			return nil
		}
		existing, err := st.GetFileByPath(ctx, path)
		if err == nil && existing.Size == info.Size() && existing.MTime == info.ModTime().Unix() {
			res.Unchanged++
			return nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		sc.consider(ctx, &res, lib, plugins, path, info)
		return nil
	})
	if walkErr != nil && res.Error == "" {
		res.Error = walkErr.Error()
	}
	return res
}

func (sc *Scanner) consider(ctx context.Context, res *ScanResult, lib store.LibrarySettings, plugins []ActivePlugin, path string, info fs.FileInfo) {
	st := sc.Sched.Store
	ext := strings.ToLower(filepath.Ext(path))
	f := &store.LibraryFile{Path: path, Size: info.Size(), MTime: info.ModTime().Unix()}
	var pinfo *probe.Info
	if mediaExts[ext] {
		pi, raw, err := probe.File(ctx, path)
		if err != nil {
			f.ProbeError, f.Status, f.Reason = err.Error(), "failed", err.Error()
			res.ProbeError++
			sc.Log.Warn("scan: probe failed", "path", path, "err", err)
			_ = st.UpsertFile(ctx, f)
			return
		}
		pinfo = pi
		f.Probe, f.Width, f.Height, f.Codec, f.Duration = string(raw), pi.Width, pi.Height, pi.Codec, pi.Duration
		if b, err := json.Marshal(pi); err == nil {
			f.Probe = string(b)
		}
	}
	rf := lib.ResolutionFilter
	if rf.Enabled && pinfo.HasVideo() && !rf.IsHighRes(pinfo.Width, pinfo.Height) {
		f.Status = "filtered"
		f.Reason = fmt.Sprintf("%dx%d is below the %dp / %dpx threshold", pinfo.Width, pinfo.Height, rf.MinHeight, rf.MinWidth)
		res.Filtered++
		_ = st.UpsertFile(ctx, f)
		return
	}
	cand := plugin.Candidate{Path: path, Ext: ext, Size: info.Size(), Probe: pinfo}
	var chosen *ActivePlugin
	var reasons []string
	for i := range plugins {
		ok, why := plugins[i].Exec.Accepts(cand, plugins[i].Config)
		if ok {
			chosen = &plugins[i]
			break
		}
		reasons = append(reasons, plugins[i].Exec.Manifest().ID+": "+why)
	}
	if chosen == nil {
		f.Status, f.Reason = "ignored", strings.Join(reasons, "; ")
		res.Ignored++
		_ = st.UpsertFile(ctx, f)
		return
	}
	f.Status = "queued"
	if err := st.UpsertFile(ctx, f); err != nil {
		sc.Log.Error("scan: save file", "path", path, "err", err)
		return
	}
	rel, _ := filepath.Rel(lib.SourceDir, path)
	j := &store.Job{FileID: f.ID, SourcePath: path, RelPath: rel, PluginID: chosen.Exec.Manifest().ID,
		Width: f.Width, Height: f.Height, Duration: f.Duration, Size: f.Size, MaxAttempts: lib.MaxAttempts,
		HighRes: pinfo.HasVideo() && rf.IsHighRes(pinfo.Width, pinfo.Height)}
	created, err := st.EnqueueJob(ctx, j)
	if err != nil {
		sc.Log.Error("scan: enqueue", "path", path, "err", err)
		return
	}
	if created {
		res.Queued++
		desc := "queued for " + j.PluginID
		if pinfo.HasVideo() {
			desc += fmt.Sprintf(" (%s %dx%d)", pinfo.Codec, pinfo.Width, pinfo.Height)
		}
		sc.Sched.event(ctx, j.ID, "info", "", desc, "file", path)
	}
}
