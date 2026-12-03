package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Job statuses.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobCompleted = "completed"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// ErrLeaseLost is returned when a worker reports on a job it no longer owns
// (lease expired and was reassigned, job cancelled and finalised, node unlinked).
var ErrLeaseLost = errors.New("job lease lost")

// Job is a unit of work processed by a plugin on a node.
type Job struct {
	ID              int64   `json:"id"`
	FileID          int64   `json:"file_id"`
	SourcePath      string  `json:"source_path"`
	RelPath         string  `json:"rel_path"`
	PluginID        string  `json:"plugin_id"`
	Status          string  `json:"status"`
	Stage           string  `json:"stage"`
	Progress        float64 `json:"progress"`
	ETASeconds      int64   `json:"eta_seconds"`
	HighRes         bool    `json:"high_res"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	Duration        float64 `json:"duration"`
	Size            int64   `json:"size"`
	NodeID          string  `json:"node_id"`
	NodeName        string  `json:"node_name"`
	WorkerID        string  `json:"worker_id"`
	LeaseExpiresTS  int64   `json:"lease_expires_ts"`
	Attempts        int     `json:"attempts"`
	MaxAttempts     int     `json:"max_attempts"`
	CancelRequested bool    `json:"cancel_requested"`
	Error           string  `json:"error"`
	LogTail         string  `json:"log_tail,omitempty"`
	OutputPath      string  `json:"output_path"`
	OutputSize      int64   `json:"output_size"`
	Note            string  `json:"note"`
	CreatedTS       int64   `json:"created_ts"`
	StartedTS       int64   `json:"started_ts"`
	ProgressStartTS int64   `json:"-"`
	FinishedTS      int64   `json:"finished_ts"`
	UpdatedTS       int64   `json:"updated_ts"`
	// Outputs lists every delivered file (primary first).
	Outputs []JobOutput `json:"outputs"`
}

// JobOutput is one delivered file.
type JobOutput struct {
	Role       string `json:"role"` // primary | secondary
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Codec      string `json:"codec,omitempty"`
	Downscaled bool   `json:"downscaled"`
	Note       string `json:"note,omitempty"`
}

const jobCols = `id, file_id, source_path, rel_path, plugin_id, status, stage, progress, eta_seconds, high_res, width, height, duration, size,
	node_id, node_name, worker_id, lease_expires_ts, attempts, max_attempts, cancel_requested, error, log_tail, output_path, output_size, note,
	created_ts, started_ts, progress_start_ts, finished_ts, updated_ts, outputs`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var hr, cr int
	var outputs string
	err := row.Scan(&j.ID, &j.FileID, &j.SourcePath, &j.RelPath, &j.PluginID, &j.Status, &j.Stage, &j.Progress, &j.ETASeconds, &hr, &j.Width, &j.Height, &j.Duration, &j.Size,
		&j.NodeID, &j.NodeName, &j.WorkerID, &j.LeaseExpiresTS, &j.Attempts, &j.MaxAttempts, &cr, &j.Error, &j.LogTail, &j.OutputPath, &j.OutputSize, &j.Note,
		&j.CreatedTS, &j.StartedTS, &j.ProgressStartTS, &j.FinishedTS, &j.UpdatedTS, &outputs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.HighRes, j.CancelRequested = hr == 1, cr == 1
	j.Outputs = []JobOutput{}
	_ = json.Unmarshal([]byte(outputs), &j.Outputs)
	return &j, nil
}

// EnqueueJob creates a queued job unless the file already has an active one.
func (s *Store) EnqueueJob(ctx context.Context, j *Job) (bool, error) {
	if j.FileID != 0 {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE file_id = ? AND status IN ('queued','running')`, j.FileID).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return false, nil
		}
	}
	t := now()
	if j.MaxAttempts <= 0 {
		j.MaxAttempts = 3
	}
	err := s.db.QueryRowContext(ctx, `INSERT INTO jobs(file_id, source_path, rel_path, plugin_id, status, stage, high_res, width, height, duration, size, max_attempts, created_ts, updated_ts)
		VALUES (?, ?, ?, ?, 'queued', 'queued', ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		j.FileID, j.SourcePath, j.RelPath, j.PluginID, boolInt(j.HighRes), j.Width, j.Height, j.Duration, j.Size, j.MaxAttempts, t, t).Scan(&j.ID)
	if err != nil {
		return false, err
	}
	j.Status, j.Stage, j.CreatedTS = JobQueued, "queued", t
	return true, nil
}

// ClaimParams scopes which jobs a worker may lease.
type ClaimParams struct {
	NodeID       string
	NodeName     string
	WorkerID     string
	PluginIDs    []string // plugins that are enabled AND supported by this node
	AllowHighRes bool
	LeaseSeconds int64
}

// ClaimJob atomically leases the oldest eligible queued job. Returns nil if none.
func (s *Store) ClaimJob(ctx context.Context, p ClaimParams) (*Job, error) {
	if len(p.PluginIDs) == 0 {
		return nil, nil
	}
	ph := strings.Repeat("?,", len(p.PluginIDs))
	ph = ph[:len(ph)-1]
	t := now()
	args := []any{p.NodeID, p.NodeName, p.WorkerID, t + p.LeaseSeconds, t, t}
	for _, id := range p.PluginIDs {
		args = append(args, id)
	}
	args = append(args, boolInt(p.AllowHighRes))
	q := fmt.Sprintf(`UPDATE jobs SET status = 'running', stage = 'starting', progress = 0, eta_seconds = -1, node_id = ?, node_name = ?, worker_id = ?,
		lease_expires_ts = ?, attempts = attempts + 1, started_ts = ?, progress_start_ts = 0, cancel_requested = 0, updated_ts = ?
		WHERE id = (SELECT id FROM jobs WHERE status = 'queued' AND plugin_id IN (%s) AND (high_res = 0 OR ? = 1) ORDER BY id ASC LIMIT 1)
		RETURNING `+jobCols, ph)
	j, err := scanJob(s.db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return j, err
}

// ProgressUpdate is reported by a worker while it holds a lease.
type ProgressUpdate struct {
	Stage    string  `json:"stage"`
	Progress float64 `json:"progress"`
}

// UpdateProgress records progress, extends the lease, and returns whether the
// user has requested cancellation.
func (s *Store) UpdateProgress(ctx context.Context, id int64, nodeID string, u ProgressUpdate, leaseSeconds int64) (bool, error) {
	j, err := s.GetJob(ctx, id)
	if err != nil {
		return false, err
	}
	if j.Status != JobRunning || j.NodeID != nodeID {
		return false, ErrLeaseLost
	}
	t := now()
	if u.Progress < 0 {
		u.Progress = 0
	}
	if u.Progress > 1 {
		u.Progress = 1
	}
	stage := u.Stage
	if stage == "" {
		stage = j.Stage
	}
	// ETA is measured against the stage that is reporting progress: when the
	// stage changes, restart the clock so a slow upload doesn't skew encoding.
	pst := j.ProgressStartTS
	if stage != j.Stage || pst == 0 {
		pst = t
	}
	eta := int64(-1)
	if u.Progress >= 0.01 && u.Progress < 1 && t > pst {
		elapsed := float64(t - pst)
		eta = int64(elapsed/u.Progress*(1-u.Progress) + 0.5)
	} else if u.Progress >= 1 {
		eta = 0
	}
	_, err = s.db.ExecContext(ctx, `UPDATE jobs SET stage = ?, progress = ?, eta_seconds = ?, progress_start_ts = ?, lease_expires_ts = ?, updated_ts = ? WHERE id = ? AND status = 'running' AND node_id = ?`,
		stage, u.Progress, eta, pst, t+leaseSeconds, t, id, nodeID)
	return j.CancelRequested, err
}

// CompleteJob marks a job completed. outputs lists every delivered file.
func (s *Store) CompleteJob(ctx context.Context, id int64, nodeID, outputPath string, outputSize int64, note string, outputs []JobOutput) error {
	t := now()
	if outputs == nil {
		outputs = []JobOutput{}
	}
	ob, _ := json.Marshal(outputs)
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'completed', stage = 'done', progress = 1, eta_seconds = 0, output_path = ?, output_size = ?, note = ?, outputs = ?,
		error = '', finished_ts = ?, updated_ts = ?, lease_expires_ts = 0 WHERE id = ? AND status = 'running' AND node_id = ?`, outputPath, outputSize, note, string(ob), t, t, id, nodeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLeaseLost
	}
	return nil
}

// FailJob marks a job failed (or cancelled) with an explicit reason.
func (s *Store) FailJob(ctx context.Context, id int64, nodeID, reason, logTail string, cancelled bool) error {
	t := now()
	status := JobFailed
	if cancelled {
		status = JobCancelled
	}
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, stage = ?, eta_seconds = -1, error = ?, log_tail = ?, finished_ts = ?, updated_ts = ?, lease_expires_ts = 0
		WHERE id = ? AND status = 'running' AND node_id = ?`, status, status, reason, logTail, t, t, id, nodeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLeaseLost
	}
	return nil
}

// ReapResult describes a job whose lease expired.
type ReapResult struct {
	Job      *Job
	Requeued bool
	Reason   string
	FileID   int64
}

// ReapExpiredLeases requeues (or fails, when out of attempts) running jobs whose
// lease has expired — i.e. the owning node stopped heart-beating.
func (s *Store) ReapExpiredLeases(ctx context.Context) ([]ReapResult, error) {
	return s.releaseJobs(ctx, `status = 'running' AND lease_expires_ts > 0 AND lease_expires_ts < ?`, []any{now()}, "lease expired: node %q stopped reporting progress")
}

// ReleaseNodeJobs requeues all running jobs held by a node (unlink / restart).
func (s *Store) ReleaseNodeJobs(ctx context.Context, nodeID, why string) ([]ReapResult, error) {
	return s.releaseJobs(ctx, `status = 'running' AND node_id = ?`, []any{nodeID}, "released from node %q: "+why)
}

func (s *Store) releaseJobs(ctx context.Context, where string, args []any, reasonFmt string) ([]ReapResult, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	var jobs []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	var out []ReapResult
	t := now()
	for _, j := range jobs {
		reason := fmt.Sprintf(reasonFmt, j.NodeName)
		r := ReapResult{Job: j, Reason: reason, FileID: j.FileID}
		if j.CancelRequested {
			_, err = s.db.ExecContext(ctx, `UPDATE jobs SET status = 'cancelled', stage = 'cancelled', error = ?, finished_ts = ?, updated_ts = ?, lease_expires_ts = 0 WHERE id = ?`,
				"cancelled by user ("+reason+")", t, t, j.ID)
		} else if j.Attempts < j.MaxAttempts {
			r.Requeued = true
			_, err = s.db.ExecContext(ctx, `UPDATE jobs SET status = 'queued', stage = 'queued', progress = 0, eta_seconds = -1, node_id = '', node_name = '', worker_id = '',
				lease_expires_ts = 0, error = ?, updated_ts = ? WHERE id = ?`, fmt.Sprintf("%s (attempt %d/%d, requeued)", reason, j.Attempts, j.MaxAttempts), t, j.ID)
		} else {
			_, err = s.db.ExecContext(ctx, `UPDATE jobs SET status = 'failed', stage = 'failed', eta_seconds = -1, error = ?, finished_ts = ?, updated_ts = ?, lease_expires_ts = 0 WHERE id = ?`,
				fmt.Sprintf("%s (attempt %d/%d, giving up)", reason, j.Attempts, j.MaxAttempts), t, t, j.ID)
		}
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// GetJob returns one job.
func (s *Store) GetJob(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
}

// ListJobs returns jobs in the given statuses. Running jobs first, then by id.
func (s *Store) ListJobs(ctx context.Context, statuses []string, limit int, newestFirst bool) ([]*Job, error) {
	if limit <= 0 {
		limit = 100
	}
	ph := strings.Repeat("?,", len(statuses))
	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, st)
	}
	args = append(args, limit)
	order := "id ASC"
	if newestFirst {
		order = "COALESCE(NULLIF(finished_ts,0), updated_ts) DESC, id DESC"
	}
	q := `SELECT ` + jobCols + ` FROM jobs WHERE status IN (` + strings.TrimSuffix(ph, ",") + `) ORDER BY CASE status WHEN 'running' THEN 0 ELSE 1 END, ` + order + ` LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		j.LogTail = "" // keep list payloads small; fetch detail for logs
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobCounts returns the number of jobs per status.
func (s *Store) JobCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{JobQueued: 0, JobRunning: 0, JobCompleted: 0, JobFailed: 0, JobCancelled: 0}
	for rows.Next() {
		var k string
		var v int
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// RequestCancel cancels a queued job immediately, or flags a running one so its
// worker aborts on its next progress report.
func (s *Store) RequestCancel(ctx context.Context, id int64) (*Job, error) {
	t := now()
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'cancelled', stage = 'cancelled', error = 'cancelled by user before start', finished_ts = ?, updated_ts = ? WHERE id = ? AND status = 'queued'`, t, t, id); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, updated_ts = ? WHERE id = ? AND status = 'running'`, t, id); err != nil {
		return nil, err
	}
	return s.GetJob(ctx, id)
}

// RetryJob re-queues a finished job with a fresh attempt budget.
func (s *Store) RetryJob(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'queued', stage = 'queued', progress = 0, eta_seconds = -1, attempts = 0, error = '', log_tail = '', outputs = '[]',
		node_id = '', node_name = '', worker_id = '', cancel_requested = 0, started_ts = 0, finished_ts = 0, updated_ts = ? WHERE id = ? AND status IN ('failed','cancelled')`, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("job %d is not failed or cancelled", id)
	}
	return nil
}

// DeleteFinishedJobs removes completed/failed/cancelled jobs (optionally one).
func (s *Store) DeleteFinishedJobs(ctx context.Context, id int64, statuses []string) (int64, error) {
	if len(statuses) == 0 {
		statuses = []string{JobCompleted, JobFailed, JobCancelled}
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",")
	args := []any{}
	for _, st := range statuses {
		args = append(args, st)
	}
	q := `DELETE FROM jobs WHERE status IN (` + ph + `)`
	if id > 0 {
		q += ` AND id = ?`
		args = append(args, id)
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM job_events WHERE job_id NOT IN (SELECT id FROM jobs)`)
	return n, nil
}

// JobEvent is one structured log line attached to a job.
type JobEvent struct {
	ID      int64  `json:"id"`
	JobID   int64  `json:"job_id"`
	TS      int64  `json:"ts"`
	Level   string `json:"level"`
	NodeID  string `json:"node_id"`
	Message string `json:"message"`
}

// AddJobEvent appends to a job's event log.
func (s *Store) AddJobEvent(ctx context.Context, jobID int64, level, nodeID, msg string) error {
	if len(msg) > 8000 {
		msg = msg[:8000] + "…"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO job_events(job_id, ts, level, node_id, message) VALUES (?, ?, ?, ?, ?)`, jobID, now(), level, nodeID, msg)
	return err
}

// ListJobEvents returns the most recent events for a job (oldest first).
func (s *Store) ListJobEvents(ctx context.Context, jobID int64, limit int) ([]JobEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, job_id, ts, level, node_id, message FROM (SELECT * FROM job_events WHERE job_id = ? ORDER BY id DESC LIMIT ?) ORDER BY id ASC`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobEvent{}
	for rows.Next() {
		var e JobEvent
		if err := rows.Scan(&e.ID, &e.JobID, &e.TS, &e.Level, &e.NodeID, &e.Message); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
