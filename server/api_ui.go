package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/internal/about"
	"github.com/novapixel1010/kyberforge/internal/dashpush"
	"github.com/novapixel1010/kyberforge/internal/version"
	"github.com/novapixel1010/kyberforge/runner"
	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/store"
)

func (s *Server) routesUI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/status", s.handleStatus)

	mux.HandleFunc("GET /api/v1/jobs", s.handleListJobs)
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.handleCancelJob)
	mux.HandleFunc("POST /api/v1/jobs/{id}/retry", s.handleRetryJob)
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", s.handleDeleteJob)
	mux.HandleFunc("POST /api/v1/jobs/clear", s.handleClearJobs)

	mux.HandleFunc("GET /api/v1/settings/library", s.handleGetLibrary)
	mux.HandleFunc("PUT /api/v1/settings/library", s.handlePutLibrary)
	mux.HandleFunc("POST /api/v1/library/scan", s.handleScan)

	mux.HandleFunc("GET /api/v1/nodes", s.handleListNodes)
	mux.HandleFunc("PATCH /api/v1/nodes/{id}", s.handlePatchNode)
	mux.HandleFunc("DELETE /api/v1/nodes/{id}", s.handleDeleteNode)
	mux.HandleFunc("POST /api/v1/nodes/{id}/repair", s.handleRepairNode)
	mux.HandleFunc("POST /api/v1/pairing", s.handleCreatePairing)
	mux.HandleFunc("GET /api/v1/pairing/{id}", s.handleGetPairing)

	mux.HandleFunc("GET /api/v1/plugins", s.handleListPlugins)
	mux.HandleFunc("POST /api/v1/plugins/{id}/install", s.handleInstallPlugin(true))
	mux.HandleFunc("POST /api/v1/plugins/{id}/uninstall", s.handleInstallPlugin(false))
	mux.HandleFunc("PATCH /api/v1/plugins/{id}", s.handlePatchPlugin)

	mux.HandleFunc("GET /api/v1/about", s.handleAbout)
}

// Stats are the dashboard summary counters.
type Stats struct {
	ActiveWorkers int `json:"active_workers"`
	WorkerSlots   int `json:"worker_slots"`
	OnlineNodes   int `json:"online_nodes"`
	Nodes         int `json:"nodes"`
	Queued        int `json:"queued"`
	Running       int `json:"running"`
	Completed     int `json:"completed"`
	Failed        int `json:"failed"`
	Cancelled     int `json:"cancelled"`
}

// Snapshot is the full dashboard state pushed over SSE.
type Snapshot struct {
	Stats      Stats                `json:"stats"`
	Active     []*store.Job         `json:"active"`
	Queued     []*store.Job         `json:"queued"`
	Recent     []*store.Job         `json:"recent"`
	Nodes      []*store.Node        `json:"nodes"`
	Scanning   bool                 `json:"scanning"`
	LastScan   *runner.ScanResult   `json:"last_scan"`
	ServerTime int64                `json:"server_time"`
	Warnings   []string             `json:"warnings"`
	Problems   []*store.LibraryFile `json:"problems"`
	FileCounts map[string]int       `json:"file_counts"`
}

func (s *Server) snapshot(ctx context.Context) (*Snapshot, error) {
	counts, err := s.Store.JobCounts(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := s.Store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Nodes: nodes, ServerTime: time.Now().Unix(), Warnings: []string{}}
	snap.Stats = Stats{Queued: counts[store.JobQueued], Running: counts[store.JobRunning], Completed: counts[store.JobCompleted],
		Failed: counts[store.JobFailed], Cancelled: counts[store.JobCancelled], Nodes: len(nodes)}
	for _, n := range nodes {
		if n.Online {
			snap.Stats.OnlineNodes++
			snap.Stats.ActiveWorkers += n.ActiveWorkers
			if n.WorkersEnabled {
				snap.Stats.WorkerSlots += n.WorkerCount
			}
		}
	}
	if snap.Active, err = s.Store.ListJobs(ctx, []string{store.JobRunning}, 200, false); err != nil {
		return nil, err
	}
	if snap.Queued, err = s.Store.ListJobs(ctx, []string{store.JobQueued}, 200, false); err != nil {
		return nil, err
	}
	if snap.Recent, err = s.Store.ListJobs(ctx, []string{store.JobCompleted, store.JobFailed, store.JobCancelled}, 50, true); err != nil {
		return nil, err
	}
	if snap.Problems, err = s.Store.ListProblemFiles(ctx, 25); err != nil {
		return nil, err
	}
	if snap.FileCounts, err = s.Store.FileCounts(ctx); err != nil {
		return nil, err
	}
	snap.Scanning, snap.LastScan = s.Scanner.Status()
	snap.Warnings = s.warnings(ctx, snap)
	return snap, nil
}

// warnings surfaces conditions that would otherwise silently stall the queue.
func (s *Server) warnings(ctx context.Context, snap *Snapshot) []string {
	out := []string{}
	if snap.Stats.Queued > 0 && snap.Stats.WorkerSlots == 0 {
		out = append(out, "Jobs are queued but no online node has workers enabled (Settings → Workers).")
	}
	if snap.LastScan != nil && snap.LastScan.Error != "" {
		out = append(out, "Last library scan failed: "+snap.LastScan.Error)
	}
	lib, err := s.Store.Library(ctx)
	if err == nil && lib.HighResNodes.Enabled && snap.Stats.Queued > 0 {
		eligible := false
		for _, n := range snap.Nodes {
			if n.Online && n.WorkersEnabled && lib.HighResNodes.NodeMayClaimHighRes(n.ID) {
				eligible = true
			}
		}
		if !eligible {
			for _, j := range snap.Queued {
				if j.HighRes {
					out = append(out, "High-resolution jobs are queued but none of the nodes allowed to claim them are online with workers enabled.")
					break
				}
			}
		}
	}
	for _, n := range snap.Nodes {
		if n.Online && !n.IsLocal && n.TransferMode == store.TransferShared && n.Hardware.Mounts != nil && !n.Hardware.Mounts.OK() {
			out = append(out, fmt.Sprintf("Node %s uses shared directories but its mount check failed, so it won't claim jobs: %s (Settings → Nodes)", n.Name, n.Hardware.Mounts.Error))
		}
	}
	ca := tlsca.Current()
	for _, e := range ca.Errors {
		out = append(out, "Custom CA certificate problem: "+e+" (Settings → About)")
	}
	for _, c := range ca.Certs {
		if c.Problem != "" {
			out = append(out, fmt.Sprintf("Custom CA %q: %s (Settings → About)", c.Subject, c.Problem))
		}
	}
	if s.DashPush != nil {
		if c, err := dashpush.LoadConfig(ctx, s.Store); err == nil && c.Enabled {
			if last := s.DashPush.Last(); last != nil && !last.OK {
				out = append(out, "External dashboard push is failing: "+last.Error+" (Settings → About)")
			}
		}
	}
	if active, err := s.Sched.ActivePlugins(ctx); err == nil {
		enabled := map[string]bool{}
		for _, a := range active {
			enabled[a.Exec.Manifest().ID] = true
		}
		for _, j := range snap.Queued {
			if !enabled[j.PluginID] {
				out = append(out, fmt.Sprintf("Some queued jobs use the %q plugin, which is disabled; they will wait until it is enabled.", j.PluginID))
				break
			}
		}
	}
	return out
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, snap)
}

func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	statuses := []string{store.JobQueued, store.JobRunning, store.JobCompleted, store.JobFailed, store.JobCancelled}
	if q := r.URL.Query().Get("status"); q != "" {
		statuses = strings.Split(q, ",")
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	jobs, err := s.Store.ListJobs(r.Context(), statuses, limit, r.URL.Query().Get("order") == "recent")
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, jobs)
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	j, err := s.Store.GetJob(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	events, err := s.Store.ListJobEvents(r.Context(), id, 500)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"job": j, "events": events})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	j, err := s.Store.RequestCancel(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	_ = s.Store.AddJobEvent(r.Context(), id, "warn", "", "cancellation requested from the web UI")
	s.Log.Info("job cancel requested", "job", id, "status", j.Status)
	s.Hub.Notify()
	writeJSON(w, 200, j)
}

func (s *Server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	if err := s.Store.RetryJob(r.Context(), id); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	_ = s.Store.AddJobEvent(r.Context(), id, "info", "", "re-queued from the web UI")
	s.Hub.Notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	n, err := s.Store.DeleteFinishedJobs(r.Context(), id, nil)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if n == 0 {
		writeError(w, 400, "only finished jobs can be removed")
		return
	}
	s.Hub.Notify()
	writeJSON(w, 200, map[string]int64{"deleted": n})
}

func (s *Server) handleClearJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Statuses []string `json:"statuses"`
	}
	_ = readJSON(r, &body)
	for _, st := range body.Statuses {
		if st != store.JobCompleted && st != store.JobFailed && st != store.JobCancelled {
			writeError(w, 400, "can only clear completed, failed or cancelled jobs")
			return
		}
	}
	n, err := s.Store.DeleteFinishedJobs(r.Context(), 0, body.Statuses)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Hub.Notify()
	writeJSON(w, 200, map[string]int64{"deleted": n})
}

func (s *Server) handleGetLibrary(w http.ResponseWriter, r *http.Request) {
	lib, err := s.Store.Library(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"settings": lib, "warnings": libraryWarnings(lib)})
}

func libraryWarnings(lib store.LibrarySettings) []string {
	out := []string{}
	check := func(label, dir string) {
		if dir == "" {
			return
		}
		fi, err := os.Stat(dir)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("%s %q is not accessible: %v", label, dir, err))
		case !fi.IsDir():
			out = append(out, fmt.Sprintf("%s %q is not a directory", label, dir))
		}
	}
	check("Source directory", lib.SourceDir)
	check("Destination directory", lib.DestDir)
	if lib.DestDir != "" {
		if err := runner.ProbeWritable(lib.DestDir, runner.CoordinatorWriteProbe); err != nil && !os.IsNotExist(err) {
			out = append(out, fmt.Sprintf("Destination directory is not writable: %v", err))
		}
	}
	if lib.HighResNodes.Enabled && len(lib.HighResNodes.AllowedNodes) == 0 {
		out = append(out, "High-resolution node restriction is on but no nodes are selected: high-resolution jobs will never be claimed.")
	}
	return out
}

func (s *Server) handlePutLibrary(w http.ResponseWriter, r *http.Request) {
	var lib store.LibrarySettings
	if err := readJSON(r, &lib); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	lib.SourceDir = strings.TrimSpace(lib.SourceDir)
	lib.DestDir = strings.TrimSpace(lib.DestDir)
	switch {
	case lib.SourceDir == "" || !filepath.IsAbs(lib.SourceDir):
		writeError(w, 400, "source directory must be an absolute path")
		return
	case lib.DestDir != "" && !filepath.IsAbs(lib.DestDir):
		writeError(w, 400, "destination directory must be an absolute path")
		return
	case lib.ResolutionFilter.MinHeight < 0 || lib.ResolutionFilter.MinWidth < 0:
		writeError(w, 400, "resolution thresholds must be positive")
		return
	case lib.ScanIntervalMinutes < 0 || lib.MinFileAgeSeconds < 0:
		writeError(w, 400, "intervals must be positive")
		return
	case lib.MaxAttempts < 1 || lib.MaxAttempts > 20:
		writeError(w, 400, "max attempts must be between 1 and 20")
		return
	}
	if lib.HighResNodes.AllowedNodes == nil {
		lib.HighResNodes.AllowedNodes = []string{}
	}
	if err := s.Store.SetLibrary(r.Context(), lib); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("library settings updated", "source", lib.SourceDir, "dest", lib.DestDir, "resolution_filter", lib.ResolutionFilter.Enabled,
		"min_height", lib.ResolutionFilter.MinHeight, "high_res_restriction", lib.HighResNodes.Enabled, "allowed_nodes", lib.HighResNodes.AllowedNodes)
	s.Hub.Notify()
	writeJSON(w, 200, map[string]any{"settings": lib, "warnings": libraryWarnings(lib)})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	s.Scanner.Trigger()
	writeJSON(w, 202, map[string]bool{"triggered": true})
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.Store.ListNodes(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, nodes)
}

func (s *Server) handlePatchNode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkersEnabled *bool   `json:"workers_enabled"`
		WorkerCount    *int    `json:"worker_count"`
		Name           *string `json:"name"`
		TransferMode   *string `json:"transfer_mode"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if body.WorkerCount != nil && (*body.WorkerCount < 0 || *body.WorkerCount > 64) {
		writeError(w, 400, "worker count must be between 0 and 64")
		return
	}
	id := r.PathValue("id")
	if body.TransferMode != nil && !store.ValidTransferMode(*body.TransferMode) {
		writeError(w, 400, "transfer_mode must be \"network\" or \"shared\"")
		return
	}
	if body.TransferMode != nil {
		if cur, err := s.Store.GetNode(r.Context(), id); err == nil && cur.IsLocal {
			writeError(w, 400, "the built-in node always accesses the library directly")
			return
		}
	}
	if err := s.Store.UpdateNode(r.Context(), id, store.NodeUpdate{WorkersEnabled: body.WorkersEnabled, WorkerCount: body.WorkerCount,
		Name: body.Name, TransferMode: body.TransferMode}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	n, _ := s.Store.GetNode(r.Context(), id)
	s.Log.Info("node settings updated", "node", n.Name, "enabled", n.WorkersEnabled, "count", n.WorkerCount, "transfer_mode", n.TransferMode)
	s.Hub.Notify()
	writeJSON(w, 200, n)
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	n, err := s.Store.GetNode(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if n.IsLocal {
		writeError(w, 400, "the built-in node cannot be unlinked; disable its workers instead")
		return
	}
	if err := s.Sched.ReleaseNode(r.Context(), id, "node unlinked"); err != nil {
		s.writeStoreError(w, err)
		return
	}
	if err := s.Store.DeleteNode(r.Context(), id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	if lib, err := s.Store.Library(r.Context()); err == nil {
		kept := []string{}
		for _, a := range lib.HighResNodes.AllowedNodes {
			if a != id {
				kept = append(kept, a)
			}
		}
		lib.HighResNodes.AllowedNodes = kept
		_ = s.Store.SetLibrary(r.Context(), lib)
	}
	s.Log.Warn("node unlinked", "node", n.Name, "id", id)
	s.Hub.Notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// pairingResponse is returned once at token creation; the token is never shown again.
type pairingResponse struct {
	*store.PairingToken
	Token     string `json:"token"`
	ServerURL string `json:"server_url"`
	Image     string `json:"image"`
}

func (s *Server) serverURL(r *http.Request) string {
	if s.Cfg.PublicURL != "" {
		return strings.TrimRight(s.Cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) createPairing(w http.ResponseWriter, r *http.Request, name, repair, mode string) {
	token := "kfp_" + randHex(24)
	if !store.ValidTransferMode(mode) {
		mode = store.TransferNetwork
	}
	p := &store.PairingToken{ID: randHex(6), TokenHash: hashSecret(token), NameHint: name, RepairNode: repair, TransferMode: mode,
		ExpiresTS: time.Now().Add(time.Hour).Unix()}
	if err := s.Store.CreatePairing(r.Context(), p); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("pairing token created", "pairing", p.ID, "name_hint", name, "repair_node", repair)
	writeJSON(w, 201, pairingResponse{PairingToken: p, Token: token, ServerURL: s.serverURL(r), Image: s.Cfg.Image})
}

func (s *Server) handleCreatePairing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name         string `json:"name"`
		TransferMode string `json:"transfer_mode"`
	}
	_ = readJSON(r, &body)
	if body.TransferMode != "" && !store.ValidTransferMode(body.TransferMode) {
		writeError(w, 400, "transfer_mode must be \"network\" or \"shared\"")
		return
	}
	s.createPairing(w, r, strings.TrimSpace(body.Name), "", body.TransferMode)
}

func (s *Server) handleRepairNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.GetNode(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if n.IsLocal {
		writeError(w, 400, "the built-in node does not need pairing")
		return
	}
	s.createPairing(w, r, n.Name, n.ID, n.TransferMode)
}

func (s *Server) handleGetPairing(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetPairing(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	resp := map[string]any{"pairing": p}
	if p.NodeID != "" {
		if n, err := s.Store.GetNode(r.Context(), p.NodeID); err == nil {
			resp["node"] = n
		}
	}
	writeJSON(w, 200, resp)
}

// PluginView combines manifest, persisted state, package info and node support.
type PluginView struct {
	plugin.Manifest
	Installed     bool              `json:"installed"`
	Enabled       bool              `json:"enabled"`
	Priority      int               `json:"priority"`
	Config        plugin.Config     `json:"config"`
	Source        string            `json:"source"`
	RepoID        int64             `json:"repo_id"`
	InstalledTS   int64             `json:"installed_ts"`
	LoadError     string            `json:"load_error"`
	UpdateVersion string            `json:"update_version"`
	SupportedBy   []string          `json:"supported_by"`
	PendingNodes  []string          `json:"pending_nodes"`
	NodeErrors    map[string]string `json:"node_errors"`
	QueuedJobs    int               `json:"queued_jobs"`
}

func (s *Server) handleListPlugins(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	states, err := s.Store.ListPluginStates(ctx)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	nodes, _ := s.Store.ListNodes(ctx)
	queued, _ := s.Store.ListJobs(ctx, []string{store.JobQueued}, 100000, false)
	updates := map[string]string{}
	icons := map[string]string{}
	if cat, err := s.Plugins.Catalog(ctx); err == nil {
		for _, c := range cat {
			if c.Icon != "" && (icons[c.ID] == "" || c.RepoID == c.InstalledFrom) {
				icons[c.ID] = c.Icon
			}
			if c.State == "update" && plugins.CompareVersions(c.Version, updates[c.ID]) > 0 {
				updates[c.ID] = c.Version
			}
		}
	}
	manifests := map[string]plugin.Manifest{}
	for _, e := range s.Registry.All() {
		manifests[e.Manifest().ID] = e.Manifest()
	}
	for id, st := range states {
		if _, ok := manifests[id]; !ok && st.Source == store.SourceRepo {
			manifests[id] = pluginFromState(st)
		}
	}
	out := []PluginView{}
	for id, m := range manifests {
		v := PluginView{Manifest: m, Config: plugin.Resolve(m, nil), Source: store.SourceBuiltin, SupportedBy: []string{}, PendingNodes: []string{},
			NodeErrors: map[string]string{}, UpdateVersion: updates[id]}
		if st, ok := states[id]; ok {
			v.Installed, v.Enabled, v.Priority = st.Installed, st.Enabled, st.Priority
			v.Config = plugin.Resolve(m, st.Config)
			v.Source, v.RepoID, v.InstalledTS, v.LoadError = st.Source, st.RepoID, st.InstalledTS, st.LoadError
		}
		if v.Icon == "" {
			v.Icon = icons[id]
		}
		for _, n := range nodes {
			if msg := n.Hardware.PluginErrors[id]; msg != "" {
				v.NodeErrors[n.Name] = msg
			}
			supported := false
			for _, p := range n.Hardware.Plugins {
				supported = supported || p == id
			}
			if supported && (v.Source != store.SourceRepo || n.Hardware.PluginVersions[id] == m.Version) {
				v.SupportedBy = append(v.SupportedBy, n.Name)
			} else if v.Source == store.SourceRepo && v.Installed && n.Online && v.NodeErrors[n.Name] == "" {
				v.PendingNodes = append(v.PendingNodes, n.Name)
			}
		}
		for _, j := range queued {
			if j.PluginID == id {
				v.QueuedJobs++
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Installed != out[j].Installed {
			return out[i].Installed
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleInstallPlugin(install bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var err error
		if install {
			_, err = s.Plugins.Install(r.Context(), 0, id)
		} else {
			err = s.Plugins.Uninstall(r.Context(), id)
		}
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, 404, "plugin "+id+" is not installed")
				return
			}
			writeError(w, 400, err.Error())
			return
		}
		s.Hub.Notify()
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) pluginState(ctx context.Context, id string) (*store.PluginState, plugin.Executor, error) {
	e, ok := s.Registry.Get(id)
	if !ok {
		return nil, nil, store.ErrNotFound
	}
	st, err := s.Store.GetPluginState(ctx, id)
	if err == store.ErrNotFound {
		st = &store.PluginState{ID: id, Priority: 100, Config: map[string]any{}}
		err = nil
	}
	return st, e, err
}

func (s *Server) handlePatchPlugin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled  *bool          `json:"enabled"`
		Priority *int           `json:"priority"`
		Config   map[string]any `json:"config"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	st, e, err := s.pluginState(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !st.Installed {
		writeError(w, 400, "install the plugin first")
		return
	}
	if body.Config != nil {
		if err := plugin.Validate(e.Manifest(), body.Config); err != nil {
			writeError(w, 400, err.Error())
			return
		}
		if v, ok := e.(plugin.ConfigValidator); ok {
			if err := v.ValidateConfig(plugin.Resolve(e.Manifest(), body.Config)); err != nil {
				writeError(w, 400, err.Error())
				return
			}
		}
		st.Config = body.Config
	}
	if body.Enabled != nil {
		st.Enabled = *body.Enabled
	}
	if body.Priority != nil {
		st.Priority = *body.Priority
	}
	if err := s.Store.SavePluginState(r.Context(), st); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("plugin updated", "plugin", st.ID, "enabled", st.Enabled, "priority", st.Priority, "config_changed", body.Config != nil)
	s.Hub.Notify()
	writeJSON(w, 200, map[string]any{"state": st, "config": plugin.Resolve(e.Manifest(), st.Config)})
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	files, _ := s.Store.FileCounts(r.Context())
	writeJSON(w, 200, map[string]any{
		"build":     version.Get(),
		"uptime":    time.Since(s.Started).Round(time.Second).String(),
		"started":   s.Started.Unix(),
		"data_dir":  s.Cfg.DataDir,
		"cache_dir": s.Cfg.CacheDir,
		"files":     files,
		"tls":       tlsca.Current(),
		"project":   about.Get(),
	})
}
