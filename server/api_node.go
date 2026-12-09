package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/novapixel1010/kyberforge/runner"
	"github.com/novapixel1010/kyberforge/store"
)

type ctxKey int

const nodeKey ctxKey = 1

func (s *Server) routesNode(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/node/pair", s.handleNodePair)
	mux.Handle("POST /api/v1/node/heartbeat", s.nodeAuth(s.handleNodeHeartbeat))
	mux.Handle("POST /api/v1/node/claim", s.nodeAuth(s.handleNodeClaim))
	mux.Handle("POST /api/v1/node/jobs/{id}/progress", s.nodeAuth(s.handleNodeProgress))
	mux.Handle("POST /api/v1/node/jobs/{id}/fail", s.nodeAuth(s.handleNodeFail))
	mux.Handle("GET /api/v1/node/jobs/{id}/source", s.nodeAuth(s.handleNodeSource))
	mux.Handle("PUT /api/v1/node/jobs/{id}/result", s.nodeAuth(s.handleNodeResult))
	mux.Handle("PUT /api/v1/node/jobs/{id}/artifact", s.nodeAuth(s.handleNodeArtifact))
	mux.Handle("POST /api/v1/node/jobs/{id}/placed", s.nodeAuth(s.handleNodePlaced))
}

// nodeAuth authenticates remote nodes by their bearer key.
func (s *Server) nodeAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" {
			writeErrorCode(w, 401, "node_key_missing", "missing node key")
			return
		}
		n, err := s.Store.GetNodeByKeyHash(r.Context(), hashSecret(key))
		if errors.Is(err, store.ErrNotFound) {
			s.Log.Warn("rejected node request with unknown key", "remote", clientIP(r), "path", r.URL.Path)
			writeErrorCode(w, 401, "node_key_unknown", "unknown node key: this node was unlinked or re-paired; generate a new pairing token in Settings → Nodes")
			return
		}
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), nodeKey, n)))
	})
}

func nodeFrom(r *http.Request) *store.Node { return r.Context().Value(nodeKey).(*store.Node) }

func (s *Server) handleNodePair(w http.ResponseWriter, r *http.Request) {
	var req runner.PairRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	p, err := s.Store.GetPairingByHash(ctx, hashSecret(strings.TrimSpace(req.Token)))
	if errors.Is(err, store.ErrNotFound) {
		s.Log.Warn("pairing rejected: unknown token", "remote", clientIP(r), "name", req.Name)
		writeErrorCode(w, 401, "pairing_token_invalid", "invalid pairing token")
		return
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if p.Status != "pending" {
		s.Log.Warn("pairing rejected: token not pending", "pairing", p.ID, "status", p.Status, "remote", clientIP(r))
		code := "pairing_token_used"
		if p.Status == "expired" {
			code = "pairing_token_expired"
		}
		writeErrorCode(w, 401, code, fmt.Sprintf("pairing token is %s; generate a new one", p.Status))
		return
	}
	key := "kfn_" + randHex(32)
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = p.NameHint
	}
	if name == "" && req.Hardware != nil {
		name = req.Hardware.Hostname
	}
	if name == "" {
		name = "node-" + randHex(2)
	}
	var n *store.Node
	if p.RepairNode != "" {
		n, err = s.Store.GetNode(ctx, p.RepairNode)
		if err != nil {
			_ = s.Store.UpdatePairing(ctx, p.ID, "expired", "", "node to re-pair no longer exists")
			writeError(w, 401, "the node this token re-pairs no longer exists")
			return
		}
		if err := s.Sched.ReleaseNode(ctx, n.ID, "node re-paired"); err != nil {
			s.writeStoreError(w, err)
			return
		}
	} else {
		n = &store.Node{ID: "n_" + randHex(6), WorkersEnabled: true, WorkerCount: 1, TransferMode: p.TransferMode}
	}
	n.Name, n.KeyHash, n.Version, n.Address, n.PairedTS = name, hashSecret(key), req.Version, clientIP(r), 0
	if req.Hardware != nil {
		n.Hardware = *req.Hardware
	}
	if err := s.Store.UpsertNode(ctx, n); err != nil {
		s.writeStoreError(w, err)
		return
	}
	_ = s.Store.SetNodeKey(ctx, n.ID, n.KeyHash)
	if err := s.Store.UpdatePairing(ctx, p.ID, "handshake", n.ID, "handshake received from "+clientIP(r)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("node paired", "node", n.Name, "id", n.ID, "remote", clientIP(r), "repair", p.RepairNode != "", "version", req.Version)
	s.Hub.Notify()
	writeJSON(w, 200, runner.PairResponse{NodeID: n.ID, NodeName: n.Name, NodeKey: key})
}

func (s *Server) handleNodeHeartbeat(w http.ResponseWriter, r *http.Request) {
	var hb runner.Heartbeat
	if err := readJSON(r, &hb); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	cfg, err := s.Sched.Heartbeat(r.Context(), nodeFrom(r).ID, clientIP(r), hb)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, cfg)
}

func (s *Server) handleNodeClaim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkerID string `json:"worker_id"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	a, err := s.Sched.Claim(r.Context(), nodeFrom(r).ID, body.WorkerID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if a == nil {
		writeJSON(w, 200, map[string]any{})
		return
	}
	writeJSON(w, 200, a)
}

func (s *Server) handleNodeProgress(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	var p runner.ProgressReport
	if err := readJSON(r, &p); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	cancel, err := s.Sched.Progress(r.Context(), nodeFrom(r).ID, id, p)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"cancel": cancel})
}

func (s *Server) handleNodeFail(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	var f runner.FailReport
	if err := readJSON(r, &f); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	s.staged.discard(id) // uploaded extras of a failed/cancelled job are never delivered
	if err := s.Sched.Fail(r.Context(), nodeFrom(r).ID, id, f); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// leasedJob returns the job only if it is currently leased to the calling node.
func (s *Server) leasedJob(w http.ResponseWriter, r *http.Request) *store.Job {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return nil
	}
	j, err := s.Store.GetJob(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return nil
	}
	if j.Status != store.JobRunning || j.NodeID != nodeFrom(r).ID {
		writeErrorCode(w, 409, "lease_lost", "job is not leased to this node")
		return nil
	}
	return j
}

func (s *Server) handleNodeSource(w http.ResponseWriter, r *http.Request) {
	j := s.leasedJob(w, r)
	if j == nil {
		return
	}
	f, err := os.Open(j.SourcePath)
	if err != nil {
		writeError(w, 500, "source file unavailable on coordinator: "+err.Error())
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, filepath.Base(j.SourcePath), st.ModTime(), f)
}

// staged holds extra outputs (e.g. secondary copies) uploaded by network-mode
// nodes until the job's final result call commits them. Entries belong to one
// node and attempt; a retry on another node discards a previous attempt's files.
type staged struct {
	mu   sync.Mutex
	jobs map[int64]*stagedSet
}

type stagedSet struct {
	node    string
	attempt int
	items   []runner.Artifact
}

func (st *staged) add(j *store.Job, a runner.Artifact) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.jobs == nil {
		st.jobs = map[int64]*stagedSet{}
	}
	cur := st.jobs[j.ID]
	if cur != nil && (cur.node != j.NodeID || cur.attempt != j.Attempts) {
		for _, old := range cur.items {
			_ = os.Remove(old.Path)
		}
		cur = nil
	}
	if cur == nil {
		cur = &stagedSet{node: j.NodeID, attempt: j.Attempts}
		st.jobs[j.ID] = cur
	}
	cur.items = append(cur.items, a)
}

// take removes and returns the staged artifacts of the job's current attempt.
func (st *staged) take(j *store.Job) []runner.Artifact {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.jobs[j.ID]
	delete(st.jobs, j.ID)
	if cur == nil {
		return nil
	}
	if cur.node != j.NodeID || cur.attempt != j.Attempts {
		for _, old := range cur.items {
			_ = os.Remove(old.Path)
		}
		return nil
	}
	return cur.items
}

// discard deletes staged files of a job (failure, cancel, skip).
func (st *staged) discard(id int64) {
	st.mu.Lock()
	cur := st.jobs[id]
	delete(st.jobs, id)
	st.mu.Unlock()
	if cur != nil {
		for _, a := range cur.items {
			_ = os.Remove(a.Path)
		}
	}
}

// receiveUpload streams the request body into the uploads directory.
func (s *Server) receiveUpload(w http.ResponseWriter, r *http.Request, j *store.Job, kind string) (string, bool) {
	dir := filepath.Join(s.Cfg.CacheDir, "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, 500, err.Error())
		return "", false
	}
	tmp := filepath.Join(dir, fmt.Sprintf("job-%d-%s-%s.upload", j.ID, kind, randHex(4)))
	f, err := os.Create(tmp)
	if err != nil {
		writeError(w, 500, err.Error())
		return "", false
	}
	nBytes, copyErr := io.Copy(f, r.Body)
	closeErr := f.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr == nil && r.ContentLength > 0 && nBytes != r.ContentLength {
		copyErr = fmt.Errorf("upload truncated: got %d of %d bytes", nBytes, r.ContentLength)
	}
	if copyErr != nil {
		os.Remove(tmp)
		s.Log.Error(kind+" upload failed", "job", j.ID, "node", nodeFrom(r).Name, "err", copyErr)
		writeError(w, 400, "upload failed: "+copyErr.Error())
		return "", false
	}
	return tmp, true
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// handleNodeArtifact stages an extra output of a network-mode job.
func (s *Server) handleNodeArtifact(w http.ResponseWriter, r *http.Request) {
	j := s.leasedJob(w, r)
	if j == nil {
		return
	}
	q := r.URL.Query()
	name := filepath.Base(q.Get("name"))
	if q.Get("name") == "" || name == "." || name == "/" {
		writeError(w, 400, "artifact needs a file name")
		return
	}
	role := q.Get("role")
	if role == "" {
		role = "secondary"
	}
	tmp, ok := s.receiveUpload(w, r, j, role)
	if !ok {
		return
	}
	s.staged.add(j, runner.Artifact{Role: role, Path: tmp, Name: name, Note: q.Get("note"), Codec: q.Get("codec"),
		Width: atoi(q.Get("width")), Height: atoi(q.Get("height")), Downscaled: q.Get("downscaled") == "true"})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleNodeResult(w http.ResponseWriter, r *http.Request) {
	j := s.leasedJob(w, r)
	if j == nil {
		return
	}
	n := nodeFrom(r)
	q := r.URL.Query()
	name := filepath.Base(q.Get("name"))
	if q.Get("name") == "" {
		name = ""
	}
	if q.Get("skipped") == "true" {
		s.staged.discard(j.ID)
		if err := s.Sched.Finalize(r.Context(), n.ID, j.ID, runner.Produced{Note: q.Get("note"), Skipped: true}); err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	tmp, ok := s.receiveUpload(w, r, j, "result")
	if !ok {
		s.staged.discard(j.ID)
		return
	}
	extra := s.staged.take(j)
	p := runner.Produced{Note: q.Get("note"), Extra: extra,
		Primary: runner.Artifact{Role: "primary", Path: tmp, Name: name, Width: atoi(q.Get("width")), Height: atoi(q.Get("height")), Codec: q.Get("codec")}}
	if err := s.Sched.Finalize(r.Context(), n.ID, j.ID, p); err != nil {
		os.Remove(tmp)
		for _, e := range extra {
			os.Remove(e.Path)
		}
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleNodePlaced completes a job whose output a shared-mode node wrote
// directly into the library. The coordinator verifies it can see the file.
func (s *Server) handleNodePlaced(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, 400, "invalid job id")
		return
	}
	var body runner.PlacedReport
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	n := nodeFrom(r)
	p := runner.Produced{Note: body.Note, Skipped: body.Skipped,
		Primary: runner.Artifact{Role: "primary", Path: body.Path, Width: body.Width, Height: body.Height, Codec: body.Codec, Size: body.Size}}
	for _, e := range body.Extra {
		role := e.Role
		if role == "" {
			role = "secondary"
		}
		p.Extra = append(p.Extra, runner.Artifact{Role: role, Path: e.Path, Note: e.Note, Width: e.Width, Height: e.Height, Codec: e.Codec, Downscaled: e.Downscaled, Size: e.Size})
	}
	if err := s.Sched.FinalizePlaced(r.Context(), n.ID, id, p); err != nil {
		if errors.Is(err, store.ErrLeaseLost) {
			writeErrorCode(w, 409, "lease_lost", err.Error())
			return
		}
		s.Log.Error("shared-mode output rejected", "job", id, "node", n.Name, "path", body.Path, "err", err)
		if errors.Is(err, runner.ErrOutputNotVisible) {
			writeErrorCode(w, 422, "output_not_visible", err.Error())
			return
		}
		writeError(w, 422, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
