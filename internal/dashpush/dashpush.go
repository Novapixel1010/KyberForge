// Package dashpush pushes KyberForge job state to an external dashboard such
// as rip-dashboard. It is disabled by default. When enabled, it POSTs a full
// snapshot (waiting, encoding, recently completed/failed) whenever the queue
// changes (debounced) and on a heartbeat, so the dashboard never has to poll.
package dashpush

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/novapixel1010/kyberforge/internal/tlsca"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/novapixel1010/kyberforge/store"
)

// Schema identifies the payload format.
const Schema = "kyberforge.dashboard.v1"

// IngestPath is appended to the configured base URL.
const IngestPath = "/api/kyberforge/ingest"

// SettingsKey is where the configuration is stored.
const SettingsKey = "dashboard_push"

// Config is the user-facing configuration (Settings → About).
type Config struct {
	Enabled         bool   `json:"enabled"`
	BaseURL         string `json:"base_url"`
	APIKey          string `json:"api_key,omitempty"`
	IntervalSeconds int    `json:"interval_seconds"` // heartbeat; changes are pushed sooner
}

// Normalize fills defaults.
func (c *Config) Normalize() {
	c.BaseURL = strings.TrimSpace(c.BaseURL)
	if c.IntervalSeconds <= 0 {
		c.IntervalSeconds = 30
	}
	if c.IntervalSeconds < 5 {
		c.IntervalSeconds = 5
	}
}

// Endpoint returns the full ingest URL for a base URL such as
// http://rip:8085 or https://movierip.example.com/.
func Endpoint(base string) (string, error) {
	base = strings.TrimSpace(base)
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("dashboard base URL %q must be an absolute http(s) URL, e.g. http://rip:8085", base)
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, IngestPath) {
		p += IngestPath
	}
	u.Path, u.RawQuery, u.Fragment, u.ForceQuery = p, "", "", false
	return u.String(), nil
}

// ---------- payload ----------

// Payload is the JSON body POSTed to the dashboard.
type Payload struct {
	Schema          string       `json:"schema"`
	Source          Source       `json:"source"`
	SentAt          time.Time    `json:"sent_at"`
	Reason          string       `json:"reason"` // change | heartbeat | test
	Stats           Stats        `json:"stats"`
	WaitingToEncode []Waiting    `json:"waiting_to_encode"`
	Encoding        []Encoding   `json:"encoding"`
	Completed       []Finished   `json:"completed"`
	Failed          []Finished   `json:"failed"`
	Nodes           []NodeStatus `json:"nodes"`
}

// Source identifies the sending KyberForge instance.
type Source struct {
	Name     string `json:"name"`
	Instance string `json:"instance"`
	Version  string `json:"version"`
	URL      string `json:"url,omitempty"`
}

// Stats are queue counters.
type Stats struct {
	Waiting       int `json:"waiting"`
	Encoding      int `json:"encoding"`
	Completed     int `json:"completed"`
	Failed        int `json:"failed"`
	NodesOnline   int `json:"nodes_online"`
	ActiveWorkers int `json:"active_workers"`
}

// Waiting is a queued job ("Waiting to encode").
type Waiting struct {
	JobID    int64     `json:"job_id"`
	Key      string    `json:"key"`   // source file name without extension (matches rip-dashboard names.json)
	Title    string    `json:"title"` // human title derived from the file name
	File     string    `json:"file"`  // source file name
	Path     string    `json:"path"`  // full source path on the KyberForge side
	RelPath  string    `json:"rel_path"`
	Size     int64     `json:"size"`
	Plugin   string    `json:"plugin"`
	Width    int       `json:"width,omitempty"`
	Height   int       `json:"height,omitempty"`
	HighRes  bool      `json:"high_res"`
	AddedAt  time.Time `json:"added_at"`
	Position int       `json:"position"` // 1 = next
	Attempts int       `json:"attempts"`
	Note     string    `json:"note,omitempty"` // e.g. previous attempt's error
}

// Encoding is an active job ("Encoding").
type Encoding struct {
	JobID      int64      `json:"job_id"`
	Key        string     `json:"key"`
	Title      string     `json:"title"`
	File       string     `json:"file"`
	Path       string     `json:"path"`
	RelPath    string     `json:"rel_path"`
	Size       int64      `json:"size"`
	Plugin     string     `json:"plugin"`
	Stage      string     `json:"stage"`               // downloading, encoding, verifying, moving, …
	Percent    float64    `json:"percent"`             // 0-100 for the current stage
	ETASeconds int64      `json:"eta_seconds"`         // -1 if unknown
	FinishAt   *time.Time `json:"finish_at,omitempty"` // absent when the ETA is unknown
	Node       string     `json:"node"`
	NodeID     string     `json:"node_id"`
	Worker     string     `json:"worker"`
	Attempt    int        `json:"attempt"`
	Duration   float64    `json:"duration_s,omitempty"` // media length
	StartedAt  time.Time  `json:"started_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Finished is a completed or failed job.
type Finished struct {
	JobID      int64  `json:"job_id"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	File       string `json:"file"`
	Path       string `json:"path"`
	OutputPath string `json:"output_path,omitempty"`
	OutputSize int64  `json:"output_size,omitempty"`
	// Outputs lists every delivered file (role "primary", "secondary").
	Outputs    []store.JobOutput `json:"outputs,omitempty"`
	Size       int64             `json:"size"`
	Status     string            `json:"status"` // completed | failed | cancelled
	Node       string            `json:"node"`
	Note       string            `json:"note,omitempty"`
	Error      string            `json:"error,omitempty"`
	StartedAt  *time.Time        `json:"started_at,omitempty"`
	FinishedAt time.Time         `json:"finished_at"`
	TookSecs   int64             `json:"took_s,omitempty"`
}

// NodeStatus is a compact node summary.
type NodeStatus struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Online        bool   `json:"online"`
	ActiveWorkers int    `json:"active_workers"`
	WorkerSlots   int    `json:"worker_slots"`
	TransferMode  string `json:"transfer_mode"`
}

var stamp = regexp.MustCompile(`_[0-9]{8}_[0-9]{6}$`)

func keyOf(path string) string {
	b := filepath.Base(path)
	return strings.TrimSuffix(b, filepath.Ext(b))
}

// titleOf mirrors rip-dashboard: drop the _YYYYmmdd_HHMMSS stamp, _ → space.
func titleOf(path string) string {
	return strings.ReplaceAll(stamp.ReplaceAllString(keyOf(path), ""), "_", " ")
}

func ts(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// Build assembles a snapshot from the store.
func Build(ctx context.Context, st *store.Store, src Source, reason string) (*Payload, error) {
	p := &Payload{Schema: Schema, Source: src, SentAt: time.Now().UTC(), Reason: reason,
		WaitingToEncode: []Waiting{}, Encoding: []Encoding{}, Completed: []Finished{}, Failed: []Finished{}, Nodes: []NodeStatus{}}
	queued, err := st.ListJobs(ctx, []string{store.JobQueued}, 500, false)
	if err != nil {
		return nil, err
	}
	for i, j := range queued {
		p.WaitingToEncode = append(p.WaitingToEncode, Waiting{JobID: j.ID, Key: keyOf(j.SourcePath), Title: titleOf(j.SourcePath), File: filepath.Base(j.SourcePath),
			Path: j.SourcePath, RelPath: j.RelPath, Size: j.Size, Plugin: j.PluginID, Width: j.Width, Height: j.Height, HighRes: j.HighRes,
			AddedAt: ts(j.CreatedTS), Position: i + 1, Attempts: j.Attempts, Note: j.Error})
	}
	running, err := st.ListJobs(ctx, []string{store.JobRunning}, 200, false)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, j := range running {
		e := Encoding{JobID: j.ID, Key: keyOf(j.SourcePath), Title: titleOf(j.SourcePath), File: filepath.Base(j.SourcePath), Path: j.SourcePath,
			RelPath: j.RelPath, Size: j.Size, Plugin: j.PluginID, Stage: j.Stage, Percent: float64(int(j.Progress*1000)) / 10, ETASeconds: j.ETASeconds,
			Node: j.NodeName, NodeID: j.NodeID, Worker: j.WorkerID, Attempt: j.Attempts, Duration: j.Duration, StartedAt: ts(j.StartedTS), UpdatedAt: ts(j.UpdatedTS)}
		if j.ETASeconds >= 0 {
			left := j.ETASeconds - (now.Unix() - j.UpdatedTS)
			if left < 0 {
				left = 0
			}
			fa := now.Add(time.Duration(left) * time.Second).UTC()
			e.FinishAt = &fa
		}
		p.Encoding = append(p.Encoding, e)
	}
	done, err := st.ListJobs(ctx, []string{store.JobCompleted, store.JobFailed, store.JobCancelled}, 50, true)
	if err != nil {
		return nil, err
	}
	for _, j := range done {
		f := Finished{JobID: j.ID, Key: keyOf(j.SourcePath), Title: titleOf(j.SourcePath), File: filepath.Base(j.SourcePath), Path: j.SourcePath,
			OutputPath: j.OutputPath, OutputSize: j.OutputSize, Outputs: j.Outputs, Size: j.Size, Status: j.Status, Node: j.NodeName, Note: j.Note, Error: j.Error,
			FinishedAt: ts(j.FinishedTS)}
		if j.StartedTS > 0 {
			sa := ts(j.StartedTS)
			f.StartedAt = &sa
		}
		if j.FinishedTS > 0 && j.StartedTS > 0 {
			f.TookSecs = j.FinishedTS - j.StartedTS
		}
		if j.Status == store.JobCompleted {
			p.Completed = append(p.Completed, f)
		} else {
			p.Failed = append(p.Failed, f)
		}
	}
	counts, err := st.JobCounts(ctx)
	if err != nil {
		return nil, err
	}
	p.Stats = Stats{Waiting: counts[store.JobQueued], Encoding: counts[store.JobRunning], Completed: counts[store.JobCompleted], Failed: counts[store.JobFailed]}
	if nodes, err := st.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			slots := 0
			if n.WorkersEnabled {
				slots = n.WorkerCount
			}
			mode := n.TransferMode
			if n.IsLocal {
				mode = "local"
			}
			p.Nodes = append(p.Nodes, NodeStatus{ID: n.ID, Name: n.Name, Online: n.Online, ActiveWorkers: n.ActiveWorkers, WorkerSlots: slots, TransferMode: mode})
			if n.Online {
				p.Stats.NodesOnline++
				p.Stats.ActiveWorkers += n.ActiveWorkers
			}
		}
	}
	return p, nil
}

// ---------- pusher ----------

// Result describes the outcome of one push.
type Result struct {
	OK         bool      `json:"ok"`
	Reason     string    `json:"reason"`
	URL        string    `json:"url"`
	StatusCode int       `json:"status_code,omitempty"`
	Status     string    `json:"status,omitempty"`
	Body       string    `json:"body,omitempty"`  // start of the dashboard's response
	Error      string    `json:"error,omitempty"` // connection / HTTP / config error
	DurationMs int64     `json:"duration_ms"`
	At         time.Time `json:"at"`
	Items      int       `json:"items"`
}

// Pusher sends snapshots in the background.
type Pusher struct {
	Store  *store.Store
	Log    *slog.Logger
	Source Source
	Client *http.Client

	notify chan struct{}
	mu     sync.Mutex
	last   *Result
	fails  int
}

// NewPusher creates a pusher.
func NewPusher(st *store.Store, log *slog.Logger, src Source) *Pusher {
	return &Pusher{Store: st, Log: log, Source: src, Client: &http.Client{Timeout: 10 * time.Second}, notify: make(chan struct{}, 1)}
}

// LoadConfig reads the stored configuration.
func LoadConfig(ctx context.Context, st *store.Store) (Config, error) {
	var c Config
	_, err := st.GetJSON(ctx, SettingsKey, &c)
	c.Normalize()
	return c, err
}

// Notify schedules a push soon (coalesced and debounced).
func (p *Pusher) Notify() {
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

// Last returns the most recent push result.
func (p *Pusher) Last() *Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		return nil
	}
	r := *p.last
	return &r
}

// minGap limits how often state changes are pushed (progress changes often).
const minGap = 3 * time.Second

// Run pushes on change and on the configured heartbeat until ctx is done.
func (p *Pusher) Run(ctx context.Context) {
	var lastPush time.Time
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	pending := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.notify:
			pending = true
		case <-tick.C:
		}
		cfg, err := LoadConfig(ctx, p.Store)
		if err != nil || !cfg.Enabled {
			continue
		}
		heartbeat := time.Since(lastPush) >= time.Duration(cfg.IntervalSeconds)*time.Second
		if !(pending && time.Since(lastPush) >= minGap) && !heartbeat {
			continue
		}
		reason := "heartbeat"
		if pending {
			reason = "change"
		}
		pending = false
		lastPush = time.Now()
		p.record(p.Push(ctx, cfg, reason))
	}
}

func (p *Pusher) record(r Result) {
	p.mu.Lock()
	prevOK := p.last == nil || p.last.OK
	p.last = &r
	if r.OK {
		p.fails = 0
	} else {
		p.fails++
	}
	fails := p.fails
	p.mu.Unlock()
	switch {
	case !r.OK && (prevOK || fails%20 == 0):
		p.Log.Warn("dashboard push failed", "url", r.URL, "status", r.StatusCode, "err", r.Error, "consecutive_failures", fails)
	case r.OK && !prevOK:
		p.Log.Info("dashboard push recovered", "url", r.URL)
	}
}

// Push builds and sends one snapshot. It never panics and always explains failures.
func (p *Pusher) Push(ctx context.Context, cfg Config, reason string) Result {
	start := time.Now()
	r := Result{Reason: reason, At: start.UTC()}
	defer func() { r.DurationMs = time.Since(start).Milliseconds() }()
	endpoint, err := Endpoint(cfg.BaseURL)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.URL = endpoint
	payload, err := Build(ctx, p.Store, p.Source, reason)
	if err != nil {
		r.Error = "building payload: " + err.Error()
		return r
	}
	r.Items = len(payload.WaitingToEncode) + len(payload.Encoding) + len(payload.Completed) + len(payload.Failed)
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		r.Error = err.Error()
		return r
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "KyberForge/"+p.Source.Version)
	req.Header.Set("X-KyberForge-Schema", Schema)
	if k := strings.TrimSpace(cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		r.Error = "connection failed: " + tlsca.Explain(err)
		return r
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	r.StatusCode, r.Status = resp.StatusCode, resp.Status
	r.Body = strings.TrimSpace(string(b))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := r.Body
		var e struct{ Error, Message string }
		if json.Unmarshal(b, &e) == nil && (e.Message != "" || e.Error != "") {
			msg = e.Message
			if msg == "" {
				msg = e.Error
			}
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		r.Error = fmt.Sprintf("dashboard returned HTTP %s", resp.Status)
		if msg != "" {
			r.Error += ": " + msg
		}
		if resp.StatusCode == http.StatusNotFound {
			r.Error += " — is this a rip-dashboard with KyberForge ingest (" + IngestPath + ")?"
		}
		return r
	}
	r.OK = true
	return r
}
