package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/store"
)

func (s *Server) routesRepos(mux *http.ServeMux) {
	// Canonical /api/v1 paths plus the short /api aliases.
	for _, p := range []string{"/api/v1", "/api"} {
		mux.HandleFunc("GET "+p+"/repos", s.handleListRepos)
		mux.HandleFunc("POST "+p+"/repos", s.handleAddRepo)
		mux.HandleFunc("DELETE "+p+"/repos/{id}", s.handleDeleteRepo)
		mux.HandleFunc("POST "+p+"/repos/refresh", s.handleRefreshRepos)
		mux.HandleFunc("GET "+p+"/repos/plugins", s.handleRepoPlugins)
		mux.HandleFunc("POST "+p+"/plugins/install", s.handleInstallFromRepo)
	}
	mux.Handle("GET /api/v1/node/plugins/{id}/archive", s.nodeAuth(s.handleNodePluginArchive))
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Store.ListRepos(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, repos)
}

func (s *Server) handleAddRepo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	res, err := s.Plugins.AddRepo(r.Context(), body.URL)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	// 201 even when the first sync failed: the repo is saved and the result
	// carries the explicit error for the UI to show.
	writeJSON(w, 201, res)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid repository id")
		return
	}
	if err := s.Store.DeleteRepo(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, 404, "repository not found")
			return
		}
		writeError(w, 400, err.Error())
		return
	}
	s.Log.Info("plugin repository removed", "repo_id", id)
	s.Hub.Notify()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleRefreshRepos(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.ID == 0 {
		if q := r.URL.Query().Get("id"); q != "" {
			body.ID, _ = strconv.ParseInt(q, 10, 64)
		}
	}
	var results []plugins.RepoResult
	if body.ID > 0 {
		results = []plugins.RepoResult{s.Plugins.Refresh(r.Context(), body.ID)}
	} else {
		results = s.Plugins.RefreshAll(r.Context())
	}
	failed := 0
	for _, res := range results {
		if !res.OK {
			failed++
		}
	}
	writeJSON(w, 200, map[string]any{"results": results, "failed": failed})
}

func (s *Server) handleRepoPlugins(w http.ResponseWriter, r *http.Request) {
	items, err := s.Plugins.Catalog(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	repos, err := s.Store.ListRepos(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"plugins": items, "repos": repos})
}

func (s *Server) handleInstallFromRepo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RepoID   int64  `json:"repo_id"`
		PluginID string `json:"plugin_id"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if body.PluginID == "" {
		writeError(w, 400, "plugin_id is required")
		return
	}
	st, err := s.Plugins.Install(r.Context(), body.RepoID, body.PluginID)
	if err != nil {
		writeError(w, 422, err.Error())
		return
	}
	s.Hub.Notify()
	writeJSON(w, 200, st)
}

func (s *Server) handleNodePluginArchive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.Store.GetPluginState(r.Context(), id)
	if err != nil || st.Source != store.SourceRepo || !st.Installed {
		writeError(w, 404, "plugin "+id+" is not installed from a repository on the coordinator")
		return
	}
	p, err := s.Plugins.ArchivePath(id)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeError(w, 500, "package archive missing on coordinator: "+err.Error())
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-KF-SHA256", st.SHA256)
	http.ServeContent(w, r, id+".zip", fi.ModTime(), f)
}

// pluginFromState rebuilds a manifest for an installed package that failed to
// load, so it still shows up (with its error) instead of vanishing.
func pluginFromState(st *store.PluginState) plugin.Manifest {
	if pkg, err := plugins.ParsePackage([]byte(st.Manifest)); err == nil {
		return pkg.PluginManifest()
	}
	return plugin.Manifest{ID: st.ID, Name: st.ID, Version: st.Version, Requires: []string{}, Fields: []plugin.Field{}, Tags: []string{}}
}
