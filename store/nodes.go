package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Hardware describes a node's capabilities as detected at runtime.
type Hardware struct {
	Hostname      string   `json:"hostname"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	CPUs          int      `json:"cpus"`
	MemoryBytes   uint64   `json:"memory_bytes"`
	FFmpegVersion string   `json:"ffmpeg_version"`
	RenderDevices []string `json:"render_devices"`
	NvidiaGPUs    []string `json:"nvidia_gpus"`
	HWEncoders    []string `json:"hw_encoders"`
	Binaries      []string `json:"binaries"`
	Plugins       []string `json:"plugins"`
	// PluginVersions maps repository plugin ids to the version synced on the node.
	PluginVersions map[string]string `json:"plugin_versions,omitempty"`
	// PluginErrors explains why a plugin could not be synced or loaded on the node.
	PluginErrors map[string]string `json:"plugin_errors,omitempty"`
	// Mounts is the node's own check of the shared library directories
	// (only reported in shared transfer mode).
	Mounts *MountCheck `json:"mounts,omitempty"`
}

// Transfer modes.
const (
	TransferNetwork = "network" // download source, upload result over HTTP
	TransferShared  = "shared"  // access library mounts directly
)

// ValidTransferMode reports whether m is a known transfer mode.
func ValidTransferMode(m string) bool { return m == TransferNetwork || m == TransferShared }

// MountCheck is a node's view of the library paths in shared mode.
type MountCheck struct {
	SourceDir    string `json:"source_dir"`
	DestDir      string `json:"dest_dir"`
	SourceOK     bool   `json:"source_ok"`
	DestOK       bool   `json:"dest_ok"`
	DestWritable bool   `json:"dest_writable"`
	Error        string `json:"error,omitempty"`
	CheckedTS    int64  `json:"checked_ts"`
	// WriteCheckedTS is when the destination write test last ran (it runs
	// less often than the read-only checks; see runner.ProbeWritable).
	WriteCheckedTS int64 `json:"write_checked_ts,omitempty"`
}

// OK reports whether the node can use the shared library paths.
func (m *MountCheck) OK() bool { return m != nil && m.SourceOK && m.DestOK && m.DestWritable }

// Node is a worker node (local or remote).
type Node struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	IsLocal        bool     `json:"is_local"`
	KeyHash        string   `json:"-"`
	Hardware       Hardware `json:"hardware"`
	Version        string   `json:"version"`
	Address        string   `json:"address"`
	WorkersEnabled bool     `json:"workers_enabled"`
	WorkerCount    int      `json:"worker_count"`
	TransferMode   string   `json:"transfer_mode"`
	ActiveWorkers  int      `json:"active_workers"`
	CreatedTS      int64    `json:"created_ts"`
	PairedTS       int64    `json:"paired_ts"`
	LastSeenTS     int64    `json:"last_seen_ts"`
	Online         bool     `json:"online"`
	// DeliveryFailures counts consecutive shared-mode deliveries whose output
	// the main server could not see; reset by any successful delivery.
	DeliveryFailures int `json:"delivery_failures"`
	// PausedReason is set when KyberForge turned the node's workers off by
	// itself (cleared when a user turns them back on).
	PausedReason string `json:"paused_reason,omitempty"`
	PausedTS     int64  `json:"paused_ts,omitempty"`
}

const nodeCols = `id, name, is_local, key_hash, hardware, version, address, workers_enabled, worker_count, active_workers, created_ts, paired_ts, last_seen_ts, transfer_mode, delivery_failures, paused_reason, paused_ts`

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var hw string
	var local, enabled int
	if err := row.Scan(&n.ID, &n.Name, &local, &n.KeyHash, &hw, &n.Version, &n.Address, &enabled, &n.WorkerCount, &n.ActiveWorkers, &n.CreatedTS, &n.PairedTS, &n.LastSeenTS, &n.TransferMode, &n.DeliveryFailures, &n.PausedReason, &n.PausedTS); err != nil {
		return nil, err
	}
	n.IsLocal, n.WorkersEnabled = local == 1, enabled == 1
	_ = json.Unmarshal([]byte(hw), &n.Hardware)
	return &n, nil
}

// OnlineWindow is how long after its last heartbeat a node is considered online.
const OnlineWindow = 30

func (n *Node) computeOnline(at int64) {
	n.Online = n.LastSeenTS > 0 && at-n.LastSeenTS <= OnlineWindow
}

// ListNodes returns all nodes, local first.
func (s *Store) ListNodes(ctx context.Context) ([]*Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY is_local DESC, created_ts ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t := now()
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		n.computeOnline(t)
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetNode returns a node by id.
func (s *Store) GetNode(ctx context.Context, id string) (*Node, error) {
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n.computeOnline(now())
	return n, nil
}

// GetNodeByKeyHash authenticates a remote node.
func (s *Store) GetNodeByKeyHash(ctx context.Context, hash string) (*Node, error) {
	if hash == "" {
		return nil, ErrNotFound
	}
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM nodes WHERE key_hash = ? AND is_local = 0`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n.computeOnline(now())
	return n, nil
}

// UpsertNode inserts or replaces identity fields of a node (not worker or
// transfer settings, which belong to the user).
func (s *Store) UpsertNode(ctx context.Context, n *Node) error {
	hw, _ := json.Marshal(n.Hardware)
	if n.CreatedTS == 0 {
		n.CreatedTS = now()
	}
	if !ValidTransferMode(n.TransferMode) {
		n.TransferMode = TransferNetwork
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO nodes(id, name, is_local, key_hash, hardware, version, address, workers_enabled, worker_count, created_ts, paired_ts, last_seen_ts, transfer_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, key_hash = excluded.key_hash, hardware = excluded.hardware,
			version = excluded.version, address = excluded.address, paired_ts = excluded.paired_ts`,
		n.ID, n.Name, boolInt(n.IsLocal), n.KeyHash, string(hw), n.Version, n.Address, boolInt(n.WorkersEnabled), n.WorkerCount, n.CreatedTS, n.PairedTS, n.LastSeenTS, n.TransferMode)
	return err
}

// TouchNode records a heartbeat.
func (s *Store) TouchNode(ctx context.Context, id string, hw *Hardware, version, address string, active int) error {
	if hw != nil {
		b, _ := json.Marshal(hw)
		_, err := s.db.ExecContext(ctx, `UPDATE nodes SET hardware = ?, version = ?, address = ?, active_workers = ?, last_seen_ts = ? WHERE id = ?`, string(b), version, address, active, now(), id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE nodes SET version = ?, address = ?, active_workers = ?, last_seen_ts = ? WHERE id = ?`, version, address, active, now(), id)
	return err
}

// NodeUpdate holds optional changes to user-controlled node settings.
type NodeUpdate struct {
	WorkersEnabled *bool
	WorkerCount    *int
	Name           *string
	TransferMode   *string
}

// UpdateNode applies user-controlled settings to a node.
func (s *Store) UpdateNode(ctx context.Context, id string, u NodeUpdate) error {
	n, err := s.GetNode(ctx, id)
	if err != nil {
		return err
	}
	resume := false
	if u.WorkersEnabled != nil {
		resume = *u.WorkersEnabled && !n.WorkersEnabled
		n.WorkersEnabled = *u.WorkersEnabled
	}
	if u.WorkerCount != nil {
		n.WorkerCount = *u.WorkerCount
	}
	if u.Name != nil && *u.Name != "" {
		n.Name = *u.Name
	}
	if u.TransferMode != nil {
		if !ValidTransferMode(*u.TransferMode) {
			return fmt.Errorf("transfer mode must be %q or %q", TransferNetwork, TransferShared)
		}
		n.TransferMode = *u.TransferMode
	}
	if resume || (u.TransferMode != nil && *u.TransferMode != TransferShared) {
		// Turning workers back on (or leaving shared mode) is the user's
		// "fixed it" signal: clear the automatic pause and its counter.
		n.DeliveryFailures, n.PausedReason, n.PausedTS = 0, "", 0
	}
	_, err = s.db.ExecContext(ctx, `UPDATE nodes SET workers_enabled = ?, worker_count = ?, name = ?, transfer_mode = ?,
		delivery_failures = ?, paused_reason = ?, paused_ts = ? WHERE id = ?`,
		boolInt(n.WorkersEnabled), n.WorkerCount, n.Name, n.TransferMode, n.DeliveryFailures, n.PausedReason, n.PausedTS, id)
	return err
}

// RecordDeliveryFailure counts one more consecutive delivery whose output the
// main server could not see. When the count reaches pauseAfter (> 0) and the
// node's workers are on, it turns them off and stores reason. It returns the
// new count and whether this call paused the node.
func (s *Store) RecordDeliveryFailure(ctx context.Context, id string, pauseAfter int, reason string) (int, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var count, enabled int
	if err := tx.QueryRowContext(ctx, `UPDATE nodes SET delivery_failures = delivery_failures + 1 WHERE id = ? RETURNING delivery_failures, workers_enabled`, id).Scan(&count, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, ErrNotFound
		}
		return 0, false, err
	}
	paused := false
	if pauseAfter > 0 && count >= pauseAfter && enabled == 1 {
		if _, err := tx.ExecContext(ctx, `UPDATE nodes SET workers_enabled = 0, paused_reason = ?, paused_ts = ? WHERE id = ?`, reason, now(), id); err != nil {
			return 0, false, err
		}
		paused = true
	}
	return count, paused, tx.Commit()
}

// ResetDeliveryFailures clears the consecutive-failure counter after a
// successful delivery (no write when it is already zero).
func (s *Store) ResetDeliveryFailures(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE nodes SET delivery_failures = 0 WHERE id = ? AND delivery_failures != 0`, id)
	return err
}

// SetNodeKey rotates a node's authentication key.
func (s *Store) SetNodeKey(ctx context.Context, id, keyHash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE nodes SET key_hash = ?, paired_ts = ? WHERE id = ?`, keyHash, now(), id)
	return err
}

// DeleteNode removes a node.
func (s *Store) DeleteNode(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ? AND is_local = 0`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
