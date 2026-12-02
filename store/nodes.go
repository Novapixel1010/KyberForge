package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
}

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
	ActiveWorkers  int      `json:"active_workers"`
	CreatedTS      int64    `json:"created_ts"`
	PairedTS       int64    `json:"paired_ts"`
	LastSeenTS     int64    `json:"last_seen_ts"`
	Online         bool     `json:"online"`
}

const nodeCols = `id, name, is_local, key_hash, hardware, version, address, workers_enabled, worker_count, active_workers, created_ts, paired_ts, last_seen_ts`

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var hw string
	var local, enabled int
	if err := row.Scan(&n.ID, &n.Name, &local, &n.KeyHash, &hw, &n.Version, &n.Address, &enabled, &n.WorkerCount, &n.ActiveWorkers, &n.CreatedTS, &n.PairedTS, &n.LastSeenTS); err != nil {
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

// UpsertNode inserts or replaces identity fields of a node (not worker settings).
func (s *Store) UpsertNode(ctx context.Context, n *Node) error {
	hw, _ := json.Marshal(n.Hardware)
	if n.CreatedTS == 0 {
		n.CreatedTS = now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO nodes(id, name, is_local, key_hash, hardware, version, address, workers_enabled, worker_count, created_ts, paired_ts, last_seen_ts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, key_hash = excluded.key_hash, hardware = excluded.hardware,
			version = excluded.version, address = excluded.address, paired_ts = excluded.paired_ts`,
		n.ID, n.Name, boolInt(n.IsLocal), n.KeyHash, string(hw), n.Version, n.Address, boolInt(n.WorkersEnabled), n.WorkerCount, n.CreatedTS, n.PairedTS, n.LastSeenTS)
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

// UpdateNodeWorkers changes worker settings for a node.
func (s *Store) UpdateNodeWorkers(ctx context.Context, id string, enabled *bool, count *int, name *string) error {
	n, err := s.GetNode(ctx, id)
	if err != nil {
		return err
	}
	if enabled != nil {
		n.WorkersEnabled = *enabled
	}
	if count != nil {
		n.WorkerCount = *count
	}
	if name != nil && *name != "" {
		n.Name = *name
	}
	_, err = s.db.ExecContext(ctx, `UPDATE nodes SET workers_enabled = ?, worker_count = ?, name = ? WHERE id = ?`, boolInt(n.WorkersEnabled), n.WorkerCount, n.Name, id)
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
