package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/novapixel1010/kyberforge/runner/modules"
	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/store"
)

// DefaultRepoURL is the official KyberForge plugin repository.
const DefaultRepoURL = "https://raw.githubusercontent.com/novapixel1010/kyberforge/main/repo/repo.json"

// Manager owns repositories and repository-installed plugins on the coordinator.
type Manager struct {
	Store       *store.Store
	Registry    *plugin.Registry
	Dir         string // e.g. /config/plugins
	Log         *slog.Logger
	Client      *http.Client
	DefaultRepo string
	OnChange    func()

	mu      sync.Mutex // serialises installs/uninstalls
	builtin map[string]bool
}

func (m *Manager) changed() {
	if m.OnChange != nil {
		m.OnChange()
	}
}

// Init seeds the default repository, loads installed packages into the
// registry and refreshes repositories in the background.
func (m *Manager) Init(ctx context.Context) error {
	m.builtin = map[string]bool{}
	for _, e := range m.Registry.All() {
		m.builtin[e.Manifest().ID] = true
	}
	if m.Client == nil {
		m.Client = &http.Client{Timeout: 20 * time.Second}
	}
	if m.DefaultRepo == "" {
		m.DefaultRepo = DefaultRepoURL
	}
	if err := os.MkdirAll(filepath.Join(m.Dir, ".archives"), 0o755); err != nil {
		return fmt.Errorf("create plugin directory: %w", err)
	}
	if err := m.Store.EnsureDefaultRepo(ctx, m.DefaultRepo); err != nil {
		return err
	}
	m.loadInstalled(ctx)
	go func() {
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		m.RefreshAll(rctx)
	}()
	return nil
}

// IsBuiltin reports whether id is compiled into the binary.
func (m *Manager) IsBuiltin(id string) bool { return m.builtin[id] }

func (m *Manager) loadInstalled(ctx context.Context) {
	states, err := m.Store.ListPluginStates(ctx)
	if err != nil {
		m.Log.Error("list plugins", "err", err)
		return
	}
	for id, st := range states {
		if st.Source != store.SourceRepo || !st.Installed {
			continue
		}
		ext, _, err := LoadInstalled(m.Dir, id)
		if err != nil {
			m.Log.Error("installed plugin failed to load", "plugin", id, "err", err)
			_ = m.Store.SetPluginLoadError(ctx, id, err.Error())
			continue
		}
		m.Registry.Register(ext)
		_ = m.Store.SetPluginLoadError(ctx, id, "")
		m.Log.Info("loaded plugin package", "plugin", id, "version", ext.Pkg.Version)
	}
}

// RepoResult is the outcome of refreshing one repository.
type RepoResult struct {
	Repo     *store.PluginRepo `json:"repo"`
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Warnings []string          `json:"warnings"`
}

// Refresh fetches one repository index and stores the result.
func (m *Manager) Refresh(ctx context.Context, id int64) RepoResult {
	r, err := m.Store.GetRepo(ctx, id)
	if err != nil {
		return RepoResult{Error: err.Error()}
	}
	idx, warnings, ferr := FetchIndex(ctx, m.Client, r.URL)
	res := RepoResult{Warnings: nonNil(warnings)}
	if ferr != nil {
		res.Error = ferr.Error()
		m.Log.Warn("plugin repository refresh failed", "repo", r.URL, "err", ferr)
		_ = m.Store.SaveRepoSync(ctx, id, "", "", 0, warnings, ferr.Error())
	} else {
		b, _ := json.Marshal(idx)
		_ = m.Store.SaveRepoSync(ctx, id, idx.Name, string(b), len(idx.Plugins)+len(idx.Modules), warnings, "")
		res.OK = true
		m.Log.Info("plugin repository refreshed", "repo", r.URL, "name", idx.Name, "plugins", len(idx.Plugins), "warnings", len(warnings))
	}
	res.Repo, _ = m.Store.GetRepo(ctx, id)
	m.changed()
	return res
}

// RefreshAll refreshes every repository concurrently.
func (m *Manager) RefreshAll(ctx context.Context) []RepoResult {
	repos, err := m.Store.ListRepos(ctx)
	if err != nil {
		return []RepoResult{{Error: err.Error()}}
	}
	out := make([]RepoResult, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			out[i] = m.Refresh(ctx, id)
		}(i, r.ID)
	}
	wg.Wait()
	return out
}

// AddRepo validates, stores and immediately syncs a custom repository. The
// repository is kept even if the first sync fails so its error is visible.
func (m *Manager) AddRepo(ctx context.Context, rawURL string) (RepoResult, error) {
	u, err := ValidateRepoURL(rawURL)
	if err != nil {
		return RepoResult{}, err
	}
	r, err := m.Store.AddRepo(ctx, u, false)
	if errors.Is(err, store.ErrDuplicate) {
		return RepoResult{}, fmt.Errorf("repository %s is already configured", u)
	}
	if err != nil {
		return RepoResult{}, err
	}
	m.Log.Info("plugin repository added", "repo", u)
	return m.Refresh(ctx, r.ID), nil
}

// CatalogItem is a plugin available for install, annotated with local state.
type CatalogItem struct {
	Entry
	RepoID           int64  `json:"repo_id"`
	RepoName         string `json:"repo_name"`
	RepoURL          string `json:"repo_url"`
	Builtin          bool   `json:"builtin"`
	State            string `json:"state"` // available | installed | update | conflict
	InstalledVersion string `json:"installed_version"`
	InstalledFrom    int64  `json:"installed_from"`
}

// Catalog lists plugins from all synced repositories plus built-ins.
func (m *Manager) Catalog(ctx context.Context) ([]CatalogItem, error) {
	states, err := m.Store.ListPluginStates(ctx)
	if err != nil {
		return nil, err
	}
	repos, err := m.Store.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	out := []CatalogItem{}
	for _, e := range m.Registry.All() {
		mf := e.Manifest()
		if !m.builtin[mf.ID] {
			continue
		}
		st := states[mf.ID]
		it := CatalogItem{Entry: Entry{ID: mf.ID, Name: mf.Name, Version: mf.Version, Author: mf.Author, Summary: mf.Description,
			Description: mf.Description, Tags: nonNil(mf.Tags), Requires: nonNil(mf.Requires), Platforms: []string{"all"}, GPUs: []string{}, Versions: []VersionInfo{}},
			RepoName: "Built-in", Builtin: true, State: "available"}
		if st != nil && st.Installed {
			it.State, it.InstalledVersion = "installed", mf.Version
		}
		out = append(out, it)
	}
	for _, r := range repos {
		if r.IndexJSON == "" {
			continue
		}
		var idx Index
		if err := json.Unmarshal([]byte(r.IndexJSON), &idx); err != nil {
			continue
		}
		for _, e := range idx.Plugins {
			it := CatalogItem{Entry: e, RepoID: r.ID, RepoName: idx.Name, RepoURL: r.URL, State: "available"}
			if m.builtin[e.ID] {
				it.State = "conflict"
			} else if st := states[e.ID]; st != nil && st.Installed && st.Source == store.SourceRepo {
				it.InstalledVersion, it.InstalledFrom = st.Version, st.RepoID
				if CompareVersions(e.Version, st.Version) > 0 {
					it.State = "update"
				} else {
					it.State = "installed"
				}
			}
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func (m *Manager) findEntry(ctx context.Context, repoID int64, id string) (*Entry, *store.PluginRepo, error) {
	r, err := m.Store.GetRepo(ctx, repoID)
	if err != nil {
		return nil, nil, fmt.Errorf("repository %d not found", repoID)
	}
	if r.IndexJSON == "" {
		return nil, nil, fmt.Errorf("repository %s has not been synced successfully: %s", r.URL, r.LastError)
	}
	var idx Index
	if err := json.Unmarshal([]byte(r.IndexJSON), &idx); err != nil {
		return nil, nil, err
	}
	for i := range idx.Plugins {
		if idx.Plugins[i].ID == id {
			return &idx.Plugins[i], r, nil
		}
	}
	return nil, nil, fmt.Errorf("plugin %q is not listed in repository %s", id, idx.Name)
}

// download fetches url into a temp file, enforcing size and checksum.
func (m *Manager) download(ctx context.Context, url, wantSHA string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "KyberForge-plugin-repo/1")
	client := *m.Client
	client.Timeout = 10 * time.Minute
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download %s: %s", url, tlsca.Explain(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download %s: HTTP %s", url, resp.Status)
	}
	tmpDir := filepath.Join(m.Dir, ".downloads")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", "", err
	}
	f, err := os.CreateTemp(tmpDir, "pkg-*.zip")
	if err != nil {
		return "", "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, MaxArchiveBytes+1))
	f.Close()
	if err != nil {
		os.Remove(f.Name())
		return "", "", fmt.Errorf("download %s interrupted: %w", url, err)
	}
	if n > MaxArchiveBytes {
		os.Remove(f.Name())
		return "", "", fmt.Errorf("download %s exceeds %d MiB", url, MaxArchiveBytes>>20)
	}
	sum, err := FileSHA256(f.Name())
	if err != nil {
		os.Remove(f.Name())
		return "", "", err
	}
	if wantSHA != "" && !strings.EqualFold(sum, wantSHA) {
		os.Remove(f.Name())
		return "", "", fmt.Errorf("checksum mismatch for %s: repository lists sha256 %s but download is %s", url, wantSHA, sum)
	}
	return f.Name(), sum, nil
}

// Install downloads, verifies, extracts and registers a plugin (install or update).
func (m *Manager) Install(ctx context.Context, repoID int64, id string) (*store.PluginState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if repoID == 0 || m.builtin[id] {
		if !m.builtin[id] {
			return nil, fmt.Errorf("unknown built-in plugin %q", id)
		}
		st, err := m.Store.GetPluginState(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			st, err = &store.PluginState{ID: id, Priority: 100, Config: map[string]any{}}, nil
		}
		if err != nil {
			return nil, err
		}
		st.Installed, st.Enabled = true, true
		if err := m.Store.SavePluginState(ctx, st); err != nil {
			return nil, err
		}
		m.changed()
		return st, nil
	}
	entry, repo, err := m.findEntry(ctx, repoID, id)
	if err != nil {
		return nil, err
	}
	log := m.Log.With("plugin", id, "version", entry.Version, "repo", repo.URL)
	log.Info("installing plugin package", "url", entry.DownloadURL)
	tmp, sum, err := m.download(ctx, entry.DownloadURL, entry.SHA256)
	if err != nil {
		log.Error("plugin download failed", "err", err)
		return nil, err
	}
	defer os.Remove(tmp)
	pkg, raw, err := InstallArchive(tmp, m.Dir, entry.ID, entry.Version, sum)
	if err != nil {
		log.Error("plugin package rejected", "err", err)
		return nil, fmt.Errorf("package rejected: %w", err)
	}
	prio := 200
	if states, err := m.Store.ListPluginStates(ctx); err == nil {
		prio += len(states) * 10
	}
	if err := m.Store.SavePluginPackage(ctx, pkg.ID, repoID, pkg.Version, sum, string(raw), prio); err != nil {
		return nil, err
	}
	m.Registry.Register(&External{Pkg: pkg, Dir: filepath.Join(m.Dir, pkg.ID)})
	log.Info("plugin installed; nodes will sync it on their next heartbeat", "sha256", sum)
	m.changed()
	return m.Store.GetPluginState(ctx, pkg.ID)
}

// Uninstall removes a plugin. Built-ins are only marked uninstalled.
func (m *Manager) Uninstall(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.Store.GetPluginState(ctx, id)
	if err != nil {
		return err
	}
	if st.Source != store.SourceRepo {
		st.Installed, st.Enabled = false, false
		err = m.Store.SavePluginState(ctx, st)
	} else {
		m.Registry.Unregister(id)
		if rerr := Remove(m.Dir, id); rerr != nil {
			m.Log.Warn("remove plugin files", "plugin", id, "err", rerr)
		}
		err = m.Store.DeletePluginState(ctx, id)
	}
	if err == nil {
		m.Log.Info("plugin uninstalled", "plugin", id)
		m.changed()
	}
	return err
}

// Desired returns the repository packages every node should have.
func (m *Manager) Desired(ctx context.Context) []Sync {
	states, err := m.Store.ListPluginStates(ctx)
	if err != nil {
		return nil
	}
	out := []Sync{}
	for _, st := range states {
		if st.Source == store.SourceRepo && st.Installed && st.LoadError == "" {
			out = append(out, Sync{ID: st.ID, Version: st.Version, SHA256: st.SHA256})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ArchivePath is the stored package archive for node sync.
func (m *Manager) ArchivePath(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("invalid plugin id")
	}
	return filepath.Join(m.Dir, ".archives", id+".zip"), nil
}

// RepoModule is a compiled module advertised by a repository manifest.
type RepoModule struct {
	modules.Spec
	RepoID   int64  `json:"repo_id"`
	RepoName string `json:"repo_name"`
	RepoURL  string `json:"repo_url"`
}

// RepoModules lists Go modules advertised by all synced repositories.
func (m *Manager) RepoModules(ctx context.Context) ([]RepoModule, error) {
	repos, err := m.Store.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	out := []RepoModule{}
	for _, r := range repos {
		if r.IndexJSON == "" {
			continue
		}
		var idx Index
		if json.Unmarshal([]byte(r.IndexJSON), &idx) != nil {
			continue
		}
		for _, s := range idx.Modules {
			out = append(out, RepoModule{Spec: s, RepoID: r.ID, RepoName: idx.Name, RepoURL: r.URL})
		}
	}
	return out, nil
}
