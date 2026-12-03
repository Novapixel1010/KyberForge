package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/internal/builder"
	"github.com/novapixel1010/kyberforge/internal/version"
	"github.com/novapixel1010/kyberforge/runner/modules"
)

const (
	keyBuildPlan     = "build_plan"
	keyCustomModules = "custom_modules"
)

func (s *Server) routesBuild(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/build", s.handleBuildState)
	mux.HandleFunc("PUT /api/v1/build/plan", s.handlePutPlan)
	mux.HandleFunc("POST /api/v1/build/plan/select", s.handleSelectModule)
	mux.HandleFunc("POST /api/v1/build/plan/reset", s.handleResetPlan)
	mux.HandleFunc("GET /api/v1/build/generate", s.handleGenerate)
	mux.HandleFunc("POST /api/v1/build/modules", s.handleAddCustomModule)
	mux.HandleFunc("DELETE /api/v1/build/modules", s.handleDeleteCustomModule)
	mux.HandleFunc("POST /api/v1/build/runs", s.handleStartBuild)
	mux.HandleFunc("GET /api/v1/build/runs/{id}", s.handleGetBuild)
	mux.HandleFunc("POST /api/v1/build/runs/{id}/cancel", s.handleCancelBuild)
}

// CustomModule is a user-added Go module.
type CustomModule struct {
	modules.Spec
	Replace  string `json:"replace,omitempty"`
	Verified bool   `json:"verified"`
	Note     string `json:"note,omitempty"`
	AddedTS  int64  `json:"added_ts"`
}

func (s *Server) loadPlan(ctx context.Context, run []modules.Running) (modules.Plan, error) {
	var p modules.Plan
	ok, err := s.Store.GetJSON(ctx, keyBuildPlan, &p)
	if err != nil {
		return p, err
	}
	if !ok {
		p = modules.PlanFromRunning(run)
	}
	if p.Modules == nil {
		p.Modules = []modules.PlanModule{}
	}
	return p, nil
}

func (s *Server) savePlan(ctx context.Context, p modules.Plan) error {
	p.UpdatedTS = time.Now().Unix()
	return s.Store.SetJSON(ctx, keyBuildPlan, p)
}

func (s *Server) loadCustom(ctx context.Context) ([]CustomModule, error) {
	out := []CustomModule{}
	_, err := s.Store.GetJSON(ctx, keyCustomModules, &out)
	return out, err
}

// CatalogModule is a module card: metadata plus build status.
type CatalogModule struct {
	modules.Spec
	Source         string   `json:"source"` // core | repo | custom | unlisted
	RepoID         int64    `json:"repo_id,omitempty"`
	RepoName       string   `json:"repo_name,omitempty"`
	RepoURL        string   `json:"repo_url,omitempty"`
	Status         string   `json:"status"`
	Selected       bool     `json:"selected"`
	RunningVersion string   `json:"running_version,omitempty"`
	PlanVersion    string   `json:"plan_version,omitempty"`
	Replace        string   `json:"replace,omitempty"`
	NodesWith      []string `json:"nodes_with"`
	NodesWithout   []string `json:"nodes_without"`
	Verified       bool     `json:"verified"`
	Note           string   `json:"note,omitempty"`
}

// BuildState is everything the Plugins tab needs.
type BuildState struct {
	Running struct {
		Version     string            `json:"version"`
		CoreVersion string            `json:"core_version"`
		GoVersion   string            `json:"go_version"`
		Commit      string            `json:"commit"`
		Modules     []modules.Running `json:"modules"`
	} `json:"running"`
	Plan    modules.Plan     `json:"plan"`
	Changes []modules.Change `json:"changes"`
	Catalog []CatalogModule  `json:"catalog"`
	Builder struct {
		Available bool          `json:"available"`
		Reason    string        `json:"reason,omitempty"`
		Current   *BuildRunInfo `json:"current,omitempty"`
	} `json:"builder"`
}

func (s *Server) buildState(ctx context.Context) (*BuildState, error) {
	run := modules.RunningModules()
	plan, err := s.loadPlan(ctx, run)
	if err != nil {
		return nil, err
	}
	custom, err := s.loadCustom(ctx)
	if err != nil {
		return nil, err
	}
	st := &BuildState{Plan: plan, Changes: modules.Diff(run, plan), Catalog: []CatalogModule{}}
	v := version.Get()
	st.Running.Version, st.Running.CoreVersion, st.Running.GoVersion, st.Running.Commit, st.Running.Modules = v.Version, modules.CoreVersion(), v.GoVersion, v.Commit, run

	seen := map[string]bool{}
	add := func(c CatalogModule) {
		if seen[c.Path] {
			return
		}
		seen[c.Path] = true
		st.Catalog = append(st.Catalog, c)
	}
	for _, sp := range modules.Core {
		add(CatalogModule{Spec: sp, Source: "core", Verified: true})
	}
	if rm, err := s.Plugins.RepoModules(ctx); err == nil {
		for _, m := range rm {
			add(CatalogModule{Spec: m.Spec, Source: "repo", RepoID: m.RepoID, RepoName: m.RepoName, RepoURL: m.RepoURL, Verified: true})
		}
	}
	for _, c := range custom {
		merged := false
		for i := range st.Catalog { // a repository already describes it: keep its metadata
			if st.Catalog[i].Path == c.Path {
				st.Catalog[i].Replace, st.Catalog[i].Note = c.Replace, c.Note
				merged = true
			}
		}
		if !merged {
			add(CatalogModule{Spec: c.Spec, Source: "custom", Replace: c.Replace, Verified: c.Verified, Note: c.Note})
		}
	}
	// Modules compiled in or planned but listed nowhere (e.g. built by hand).
	for _, r := range run {
		add(CatalogModule{Spec: modules.Spec{Path: r.Path, Name: r.Path[strings.LastIndex(r.Path, "/")+1:], PluginIDs: r.PluginIDs,
			Summary: "Compiled into the running binary but not listed in any catalogue."}, Source: "unlisted"})
	}
	for _, pm := range plan.Modules {
		add(CatalogModule{Spec: modules.Spec{Path: pm.Path, Name: pm.Path[strings.LastIndex(pm.Path, "/")+1:], Summary: "Selected for the next build."}, Source: "unlisted"})
	}

	nodes, _ := s.Store.ListNodes(ctx)
	runBy := map[string]modules.Running{}
	for _, r := range run {
		runBy[r.Path] = r
	}
	planBy := map[string]modules.PlanModule{}
	for _, p := range plan.Modules {
		planBy[p.Path] = p
	}
	for i := range st.Catalog {
		c := &st.Catalog[i]
		c.Status = modules.StatusOf(c.Path, run, plan)
		if r, ok := runBy[c.Path]; ok {
			c.RunningVersion = r.Version
			if len(c.PluginIDs) == 0 {
				c.PluginIDs = r.PluginIDs
			}
		}
		if p, ok := planBy[c.Path]; ok {
			c.Selected, c.PlanVersion = true, p.Version
			if p.Replace != "" {
				c.Replace = p.Replace
			}
		}
		for _, l := range []*[]string{&c.Tags, &c.PluginIDs, &c.Options, &c.Requires, &c.Platforms, &c.GPUs} {
			if *l == nil {
				*l = []string{}
			}
		}
		c.NodesWith, c.NodesWithout = []string{}, []string{}
		for _, n := range nodes {
			hasAll := len(c.PluginIDs) > 0
			for _, id := range c.PluginIDs {
				found := false
				for _, p := range n.Hardware.Plugins {
					found = found || p == id
				}
				hasAll = hasAll && found
			}
			if hasAll {
				c.NodesWith = append(c.NodesWith, n.Name)
			} else {
				c.NodesWithout = append(c.NodesWithout, n.Name)
			}
		}
	}
	rank := map[string]int{"core": 0, "repo": 1, "custom": 2, "unlisted": 3}
	sort.SliceStable(st.Catalog, func(i, j int) bool {
		a, b := st.Catalog[i], st.Catalog[j]
		if a.Standard != b.Standard {
			return a.Standard
		}
		if rank[a.Source] != rank[b.Source] {
			return rank[a.Source] < rank[b.Source]
		}
		return a.Name < b.Name
	})
	st.Builder.Available, st.Builder.Reason = s.Builder.Enabled, s.Builder.Reason
	if cur := s.Builder.Current(); cur != nil {
		snap, _, _ := cur.Snapshot(0)
		st.Builder.Current = &snap
	}
	return st, nil
}

func (s *Server) handleBuildState(w http.ResponseWriter, r *http.Request) {
	st, err := s.buildState(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) handlePutPlan(w http.ResponseWriter, r *http.Request) {
	var p modules.Plan
	if err := readJSON(r, &p); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := p.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := s.savePlan(r.Context(), p); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.handleBuildState(w, r)
}

func (s *Server) handleSelectModule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path     string `json:"path"`
		Selected bool   `json:"selected"`
		Version  string `json:"version"`
		Replace  string `json:"replace"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	plan, err := s.loadPlan(ctx, modules.RunningModules())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	kept := []modules.PlanModule{}
	for _, m := range plan.Modules {
		if m.Path != body.Path {
			kept = append(kept, m)
		}
	}
	if body.Selected {
		kept = append(kept, modules.PlanModule{Path: body.Path, Version: body.Version, Replace: body.Replace})
	}
	plan.Modules = kept
	if err := plan.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := s.savePlan(ctx, plan); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("build plan changed", "module", body.Path, "selected", body.Selected, "version", body.Version)
	s.handleBuildState(w, r)
}

func (s *Server) handleResetPlan(w http.ResponseWriter, r *http.Request) {
	if err := s.savePlan(r.Context(), modules.PlanFromRunning(modules.RunningModules())); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.handleBuildState(w, r)
}

func (s *Server) specFromPlan(ctx context.Context, coreOverride string) (builder.Spec, map[string][]string, error) {
	st, err := s.buildState(ctx)
	if err != nil {
		return builder.Spec{}, nil, err
	}
	spec := builder.Spec{CoreVersion: st.Plan.CoreVersion}
	if coreOverride != "" {
		if err := modules.ValidateVersion(coreOverride); err != nil {
			return spec, nil, err
		}
		spec.CoreVersion = coreOverride
	}
	req := map[string][]string{}
	for _, c := range st.Catalog {
		req[c.Path] = c.Requires
	}
	for _, m := range st.Plan.Modules {
		spec.Modules = append(spec.Modules, builder.Module{Path: m.Path, Version: m.Version, Replace: m.Replace})
	}
	return spec, req, nil
}

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	spec, req, err := s.specFromPlan(r.Context(), strings.TrimSpace(r.URL.Query().Get("core_version")))
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	sn := builder.Generate(spec, builder.SnippetOptions{Image: strings.TrimSuffix(strings.Split(s.Cfg.Image, ":")[0], "/"), Requires: req})
	writeJSON(w, 200, map[string]any{"core_version": spec.CoreVersion, "snippets": sn})
}

// verifyModule looks the path up on the Go module proxy, trying parent paths
// because --with takes a package path that may live inside a larger module.
func verifyModule(ctx context.Context, path string) (module, latest string, err error) {
	proxy := "https://proxy.golang.org"
	client := &http.Client{Timeout: 10 * time.Second}
	parts := strings.Split(path, "/")
	var tried []string
	for n := len(parts); n >= 2; n-- {
		cand := strings.Join(parts[:n], "/")
		esc := escapeModule(cand)
		u := proxy + "/" + esc + "/@latest"
		tried = append(tried, cand)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := client.Do(req)
		if err != nil {
			return "", "", fmt.Errorf("could not reach %s: %s", proxy, tlsca.Explain(err))
		}
		var info struct{ Version string }
		_ = json.NewDecoder(resp.Body).Decode(&info)
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return cand, info.Version, nil
		}
		if resp.StatusCode != 404 && resp.StatusCode != 410 {
			return "", "", fmt.Errorf("%s returned HTTP %d for %s", proxy, resp.StatusCode, cand)
		}
	}
	return "", "", fmt.Errorf("not found on proxy.golang.org (tried %s). Private modules need GOPRIVATE at build time", strings.Join(tried, ", "))
}

// escapeModule applies the module proxy's case encoding (Upper → !lower).
func escapeModule(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
		} else {
			b.WriteRune(r)
		}
	}
	return url.PathEscape(b.String())
}

func (s *Server) handleAddCustomModule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Version string `json:"version"`
		Name    string `json:"name"`
		Summary string `json:"summary"`
		Replace string `json:"replace"`
		Force   bool   `json:"force"`
		Select  bool   `json:"select"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	body.Path = strings.TrimSpace(body.Path)
	if p, v, ok := strings.Cut(body.Path, "@"); ok && body.Version == "" {
		body.Path, body.Version = p, v
	}
	if err := modules.ValidatePath(body.Path); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := modules.ValidateVersion(body.Version); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if modules.IsCore(body.Path) {
		writeError(w, 400, "core modules are already in the catalogue; select them there")
		return
	}
	ctx := r.Context()
	cm := CustomModule{Spec: modules.Spec{Path: body.Path, Version: body.Version, Name: body.Name, Summary: body.Summary,
		Tags: []string{"custom"}}, Replace: body.Replace, AddedTS: time.Now().Unix()}
	if cm.Name == "" {
		cm.Name = body.Path[strings.LastIndex(body.Path, "/")+1:]
	}
	if body.Replace != "" {
		cm.Note = "local replace " + body.Replace + " (CLI builds only)"
	} else {
		mod, latest, err := verifyModule(ctx, body.Path)
		switch {
		case err != nil && !body.Force:
			writeJSON(w, 422, map[string]any{"code": "module_not_verified", "message": err.Error(), "error": err.Error(), "status": 422, "can_force": true})
			return
		case err != nil:
			cm.Note = "unverified: " + err.Error()
		default:
			cm.Verified = true
			cm.Note = "found module " + mod + " on proxy.golang.org, latest " + latest
			if cm.Version == "" {
				cm.Version = latest
			}
		}
	}
	if cm.Summary == "" {
		cm.Summary = "Custom Go plugin module."
	}
	list, err := s.loadCustom(ctx)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	kept := []CustomModule{}
	for _, c := range list {
		if c.Path != cm.Path {
			kept = append(kept, c)
		}
	}
	kept = append(kept, cm)
	if err := s.Store.SetJSON(ctx, keyCustomModules, kept); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("custom module added", "path", cm.Path, "version", cm.Version, "verified", cm.Verified)
	if body.Select {
		plan, err := s.loadPlan(ctx, modules.RunningModules())
		if err == nil {
			plan.Modules = append(plan.Modules, modules.PlanModule{Path: cm.Path, Version: cm.Version, Replace: cm.Replace})
			if plan.Validate() == nil {
				_ = s.savePlan(ctx, plan)
			}
		}
	}
	s.handleBuildState(w, r)
}

func (s *Server) handleDeleteCustomModule(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	ctx := r.Context()
	list, err := s.loadCustom(ctx)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	kept := []CustomModule{}
	for _, c := range list {
		if c.Path != path {
			kept = append(kept, c)
		}
	}
	if len(kept) == len(list) {
		writeError(w, 404, "no custom module "+path)
		return
	}
	if err := s.Store.SetJSON(ctx, keyCustomModules, kept); err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Drop it from the plan too unless it is compiled in (then removal stays pending).
	run := modules.RunningModules()
	if plan, err := s.loadPlan(ctx, run); err == nil {
		pm := []modules.PlanModule{}
		for _, m := range plan.Modules {
			if m.Path != path {
				pm = append(pm, m)
			}
		}
		plan.Modules = pm
		_ = s.savePlan(ctx, plan)
	}
	s.handleBuildState(w, r)
}

func (s *Server) handleStartBuild(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CoreVersion string `json:"core_version"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	spec, req, err := s.specFromPlan(r.Context(), body.CoreVersion)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	cmd := builder.Generate(spec, builder.SnippetOptions{Requires: req}).KFBuild
	run, err := s.Builder.Start(spec, cmd)
	if err != nil {
		writeError(w, 409, err.Error())
		return
	}
	snap, _, _ := run.Snapshot(0)
	writeJSON(w, 202, snap)
}

func (s *Server) handleGetBuild(w http.ResponseWriter, r *http.Request) {
	run, ok := s.Builder.Get(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "no such build (build history is kept in memory and cleared on restart)")
		return
	}
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	snap, lines, next := run.Snapshot(since)
	writeJSON(w, 200, map[string]any{"run": snap, "lines": lines, "next": next})
}

func (s *Server) handleCancelBuild(w http.ResponseWriter, r *http.Request) {
	if err := s.Builder.Cancel(r.PathValue("id")); err != nil {
		writeError(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
