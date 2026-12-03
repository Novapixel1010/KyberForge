// KyberForge integration for rip-dashboard.
//
// KyberForge (a distributed transcoder) can push its job state here instead
// of this dashboard polling it. It is OFF unless KYBERFORGE_TOKEN is set:
//
//	KYBERFORGE_TOKEN=some-long-secret   # required; KyberForge sends it as "Authorization: Bearer …"
//	KYBERFORGE_STALE=120                # seconds without a push before its data is hidden (default 120)
//	KYBERFORGE_ALLOW_NO_TOKEN=1         # trusted LAN only: accept pushes without a token
//
// In KyberForge: Settings → About → External Dashboard Push, base URL
// http://<this host>:8085, same token. Pushes go to POST /api/kyberforge/ingest
// with the schema "kyberforge.dashboard.v1" (documented in KyberForge's
// api/README.md).
//
// Pushed jobs are merged into the existing page data, so the current
// templates show them without changes:
//
//	waiting_to_encode → Queue (skipping files already listed from watch/)
//	encoding          → Encoding + Progress (when encode.sh isn't encoding)
//	completed         → Finished
//	failed            → Problems
//
// Every KyberForge encode (there can be several, on different nodes) is also
// in Status.KyberForge, which templates/kyberforge.html renders when you add
// {{template "kyberforge" .}} to dashboard.html (already done here).
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	kfIngestPath  = "/api/kyberforge/ingest"
	kfSchema      = "kyberforge.dashboard.v1"
	kfMaxBodySize = 4 << 20
)

// ---------- payload (matches KyberForge internal/dashpush) ----------

type kfPayload struct {
	Schema          string       `json:"schema"`
	Source          kfSource     `json:"source"`
	SentAt          time.Time    `json:"sent_at"`
	Reason          string       `json:"reason"`
	Stats           kfStats      `json:"stats"`
	WaitingToEncode []kfWaiting  `json:"waiting_to_encode"`
	Encoding        []kfEncoding `json:"encoding"`
	Completed       []kfFinished `json:"completed"`
	Failed          []kfFinished `json:"failed"`
	Nodes           []kfNode     `json:"nodes"`
}

type kfSource struct {
	Name     string `json:"name"`
	Instance string `json:"instance"`
	Version  string `json:"version"`
	URL      string `json:"url,omitempty"`
}

type kfStats struct {
	Waiting       int `json:"waiting"`
	Encoding      int `json:"encoding"`
	Completed     int `json:"completed"`
	Failed        int `json:"failed"`
	NodesOnline   int `json:"nodes_online"`
	ActiveWorkers int `json:"active_workers"`
}

type kfWaiting struct {
	JobID    int64     `json:"job_id"`
	Key      string    `json:"key"`
	Title    string    `json:"title"`
	File     string    `json:"file"`
	Path     string    `json:"path"`
	RelPath  string    `json:"rel_path"`
	Size     int64     `json:"size"`
	Plugin   string    `json:"plugin"`
	Width    int       `json:"width,omitempty"`
	Height   int       `json:"height,omitempty"`
	HighRes  bool      `json:"high_res"`
	AddedAt  time.Time `json:"added_at"`
	Position int       `json:"position"`
	Attempts int       `json:"attempts"`
	Note     string    `json:"note,omitempty"`
}

type kfEncoding struct {
	JobID      int64     `json:"job_id"`
	Key        string    `json:"key"`
	Title      string    `json:"title"`
	File       string    `json:"file"`
	Path       string    `json:"path"`
	RelPath    string    `json:"rel_path"`
	Size       int64     `json:"size"`
	Plugin     string    `json:"plugin"`
	Stage      string    `json:"stage"`
	Percent    float64   `json:"percent"`
	ETASeconds int64     `json:"eta_seconds"`
	FinishAt   time.Time `json:"finish_at,omitempty"`
	Node       string    `json:"node"`
	NodeID     string    `json:"node_id"`
	Worker     string    `json:"worker"`
	Attempt    int       `json:"attempt"`
	Duration   float64   `json:"duration_s,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Name       string    `json:"name,omitempty"` // filled from names.json here
	// ETARemaining is seconds left right now (-1 unknown), for the template.
	ETARemaining float64 `json:"eta_remaining_s"`
}

type kfFinished struct {
	JobID      int64     `json:"job_id"`
	Key        string    `json:"key"`
	Title      string    `json:"title"`
	File       string    `json:"file"`
	Path       string    `json:"path"`
	OutputPath string    `json:"output_path,omitempty"`
	OutputSize int64     `json:"output_size,omitempty"`
	Size       int64     `json:"size"`
	Status     string    `json:"status"`
	Node       string    `json:"node"`
	Note       string    `json:"note,omitempty"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
	TookSecs   int64     `json:"took_s,omitempty"`
}

type kfNode struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Online        bool   `json:"online"`
	ActiveWorkers int    `json:"active_workers"`
	WorkerSlots   int    `json:"worker_slots"`
	TransferMode  string `json:"transfer_mode"`
}

// KFView is what the page and /api/status get.
type KFView struct {
	Instance   string       `json:"instance"`
	Version    string       `json:"version"`
	URL        string       `json:"url,omitempty"`
	LastPush   time.Time    `json:"last_push"`
	Stale      bool         `json:"stale"`
	Stats      kfStats      `json:"stats"`
	Encoding   []kfEncoding `json:"encoding"`
	Nodes      []kfNode     `json:"nodes"`
	ShownInTop bool         `json:"shown_in_top"` // first encode is shown as the main "Encoding" card
}

// ---------- state ----------

var (
	kfMu       sync.Mutex
	kfLast     *kfPayload
	kfReceived time.Time
)

func kfToken() string { return strings.TrimSpace(env("KYBERFORGE_TOKEN", "")) }

func kfStaleAfter() time.Duration {
	if n, err := strconv.Atoi(env("KYBERFORGE_STALE", "")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 2 * time.Minute
}

func kfEnabled() bool {
	return kfToken() != "" || env("KYBERFORGE_ALLOW_NO_TOKEN", "") == "1"
}

func logKyberForgeConfig() {
	switch {
	case kfToken() != "":
		log.Printf("KyberForge ingest on at %s (bearer token required, stale after %s)", kfIngestPath, kfStaleAfter())
	case kfEnabled():
		log.Printf("WARNING: KyberForge ingest on at %s WITHOUT a token (KYBERFORGE_ALLOW_NO_TOKEN=1)", kfIngestPath)
	}
}

// kfError answers in the same shape KyberForge uses, so its Test Push button
// shows the reason verbatim.
func kfError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg, "error": msg, "status": status})
}

// handleKyberForgeIngest receives a snapshot pushed by KyberForge.
func handleKyberForgeIngest(w http.ResponseWriter, r *http.Request) {
	if !kfEnabled() {
		kfError(w, http.StatusForbidden, "ingest_disabled", "KyberForge ingest is off on this dashboard: set KYBERFORGE_TOKEN (and the same token in KyberForge)")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		kfError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	if want := kfToken(); want != "" {
		h := r.Header.Get("Authorization")
		ok := strings.HasPrefix(h, "Bearer ") // (no strings.CutPrefix: go.mod targets Go 1.19)
		got := strings.TrimPrefix(h, "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(want)) != 1 {
			log.Printf("kyberforge: rejected push from %s: bad or missing token", r.RemoteAddr)
			kfError(w, http.StatusUnauthorized, "unauthorized", "missing or wrong bearer token (must equal KYBERFORGE_TOKEN on the dashboard)")
			return
		}
	}
	var p kfPayload
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, kfMaxBodySize))
	if err := dec.Decode(&p); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			kfError(w, http.StatusRequestEntityTooLarge, "payload_too_large", fmt.Sprintf("payload larger than %d bytes", kfMaxBodySize))
			return
		}
		kfError(w, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}
	if p.Schema != kfSchema {
		kfError(w, http.StatusBadRequest, "unsupported_schema", fmt.Sprintf("unsupported schema %q (this dashboard understands %q)", p.Schema, kfSchema))
		return
	}
	kfMu.Lock()
	first := kfLast == nil
	kfLast, kfReceived = &p, time.Now()
	kfMu.Unlock()
	if first || p.Reason == "test" {
		log.Printf("kyberforge: %s push from %s (%s %s): %d waiting, %d encoding, %d completed, %d failed",
			p.Reason, r.RemoteAddr, p.Source.Instance, p.Source.Version, len(p.WaitingToEncode), len(p.Encoding), len(p.Completed), len(p.Failed))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"ok": true, "schema": kfSchema,
		"received": map[string]int{"waiting": len(p.WaitingToEncode), "encoding": len(p.Encoding), "completed": len(p.Completed), "failed": len(p.Failed)},
	})
}

// mergeKyberForge adds the last pushed snapshot to the page data.
func mergeKyberForge(st *Status, names map[string]string, finCut, probCut time.Time) {
	kfMu.Lock()
	p, at := kfLast, kfReceived
	kfMu.Unlock()
	if p == nil {
		return
	}
	view := &KFView{Instance: p.Source.Instance, Version: p.Source.Version, URL: p.Source.URL, LastPush: at, Stats: p.Stats,
		Encoding: []kfEncoding{}, Nodes: p.Nodes}
	st.KyberForge = view
	if time.Since(at) > kfStaleAfter() {
		view.Stale = true
		msg := fmt.Sprintf("KyberForge (%s) has not pushed for %s; its jobs are hidden until it reports again.", p.Source.Instance, time.Since(at).Round(time.Second))
		if st.Warning != "" {
			msg = st.Warning + " " + msg
		}
		st.Warning = msg
		return
	}
	// Encoding: every KyberForge encode goes to the view; the first one also
	// fills the main card when encode.sh itself is idle.
	busy := map[string]bool{}
	for _, e := range p.Encoding {
		e.Name = names[e.Key]
		e.ETARemaining = -1
		if e.ETASeconds >= 0 {
			e.ETARemaining = float64(e.ETASeconds) - time.Since(e.UpdatedAt).Seconds()
			if e.ETARemaining < 0 {
				e.ETARemaining = 0
			}
		}
		view.Encoding = append(view.Encoding, e)
		busy[e.File], busy[e.Key] = true, true
	}
	if st.Encoding == nil && len(p.Encoding) > 0 {
		e := p.Encoding[0]
		msg := "KyberForge · " + e.Stage
		if e.Node != "" {
			msg += " on " + e.Node
		}
		if extra := len(p.Encoding) - 1; extra > 0 {
			msg += fmt.Sprintf(" (+%d more)", extra)
		}
		st.Encoding = &Event{TS: e.StartedAt.Format(time.RFC3339), Stage: "encode", Status: "started", Title: e.Title,
			File: e.File, Source: e.File, Message: msg, Drive: e.Node, Time: e.StartedAt, Key: e.Key, Name: names[e.Key]}
		pr := &Progress{Percent: e.Percent, ETA: -1, Duration: e.Duration, Updated: e.UpdatedAt}
		if e.Duration > 0 {
			pr.OutTime = e.Duration * e.Percent / 100
		}
		if e.ETASeconds >= 0 {
			pr.ETA = float64(e.ETASeconds) - time.Since(e.UpdatedAt).Seconds()
			if pr.ETA < 0 {
				pr.ETA = 0
			}
		}
		pr.Stalled = time.Since(e.UpdatedAt) > stallAfter
		st.Progress = pr
		view.ShownInTop = true
	}

	// Queue: KyberForge's waiting jobs, minus anything already listed from
	// watch/ (KyberForge may watch the same folder) or being encoded.
	have := map[string]bool{}
	for _, q := range st.Queue {
		have[q.File], have[q.Key] = true, true
	}
	kept := st.Queue[:0]
	for _, q := range st.Queue {
		if !busy[q.File] && !busy[q.Key] {
			kept = append(kept, q)
		}
	}
	st.Queue = kept
	for _, w := range p.WaitingToEncode {
		if have[w.File] || have[w.Key] {
			continue
		}
		st.Queue = append(st.Queue, QueueItem{Title: w.Title, File: w.File, Added: w.AddedAt, Size: w.Size, Key: w.Key, Name: names[w.Key]})
	}
	sort.SliceStable(st.Queue, func(i, j int) bool { return st.Queue[i].Added.Before(st.Queue[j].Added) })

	// Finished / Problems, respecting the Clear buttons and KEEP_DAYS.
	for _, f := range p.Completed {
		if !f.FinishedAt.After(finCut) {
			st.Hidden++
			continue
		}
		out := f.File
		if f.OutputPath != "" {
			out = baseName(f.OutputPath)
		}
		msg := "KyberForge"
		if f.Node != "" {
			msg += " · " + f.Node
		}
		if f.Note != "" {
			msg += " · " + f.Note
		}
		st.Completed = append(st.Completed, Event{TS: f.FinishedAt.Format(time.RFC3339), Stage: "encode", Status: "done", Title: f.Title,
			File: out, Source: f.File, Message: msg, Drive: f.Node, Time: f.FinishedAt, Key: f.Key, Name: names[f.Key]})
	}
	for _, f := range p.Failed {
		if !f.FinishedAt.After(probCut) {
			st.Hidden++
			continue
		}
		msg := "KyberForge"
		if f.Node != "" {
			msg += " · " + f.Node
		}
		if f.Error != "" {
			msg += ": " + f.Error
		}
		st.Failures = append(st.Failures, Event{TS: f.FinishedAt.Format(time.RFC3339), Stage: "encode", Status: "failed", Title: f.Title,
			File: f.File, Source: f.File, Message: msg, Drive: f.Node, Time: f.FinishedAt, Key: f.Key, Name: names[f.Key]})
	}
	byTime := func(ev []Event, limit int) []Event {
		sort.SliceStable(ev, func(i, j int) bool { return ev[i].Time.After(ev[j].Time) })
		if len(ev) > limit {
			ev = ev[:limit]
		}
		return ev
	}
	st.Completed = byTime(st.Completed, listLimit)
	st.Failures = byTime(st.Failures, 20)
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}
