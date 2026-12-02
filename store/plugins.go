package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Plugin sources.
const (
	SourceBuiltin = "builtin"
	SourceRepo    = "repo"
)

// PluginState is the persisted install/enable/config state of a plugin, plus
// package metadata for plugins installed from a repository.
type PluginState struct {
	ID          string         `json:"id"`
	Installed   bool           `json:"installed"`
	Enabled     bool           `json:"enabled"`
	Priority    int            `json:"priority"`
	Config      map[string]any `json:"config"`
	Source      string         `json:"source"`
	RepoID      int64          `json:"repo_id"`
	Version     string         `json:"version"`
	SHA256      string         `json:"sha256"`
	Manifest    string         `json:"-"`
	InstalledTS int64          `json:"installed_ts"`
	LoadError   string         `json:"load_error"`
}

const pluginCols = `id, installed, enabled, priority, config, source, repo_id, version, sha256, manifest, installed_ts, load_error`

func scanPlugin(row interface{ Scan(...any) error }) (*PluginState, error) {
	var p PluginState
	var inst, en int
	var cfg string
	if err := row.Scan(&p.ID, &inst, &en, &p.Priority, &cfg, &p.Source, &p.RepoID, &p.Version, &p.SHA256, &p.Manifest, &p.InstalledTS, &p.LoadError); err != nil {
		return nil, err
	}
	p.Installed, p.Enabled = inst == 1, en == 1
	p.Config = map[string]any{}
	_ = json.Unmarshal([]byte(cfg), &p.Config)
	return &p, nil
}

// ListPluginStates returns all persisted plugin states keyed by id.
func (s *Store) ListPluginStates(ctx context.Context) (map[string]*PluginState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pluginCols+` FROM plugins`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*PluginState{}
	for rows.Next() {
		p, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		out[p.ID] = p
	}
	return out, rows.Err()
}

// GetPluginState returns the state for one plugin.
func (s *Store) GetPluginState(ctx context.Context, id string) (*PluginState, error) {
	p, err := scanPlugin(s.db.QueryRowContext(ctx, `SELECT `+pluginCols+` FROM plugins WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// SavePluginState upserts the user-controlled state (install/enable/priority/config).
func (s *Store) SavePluginState(ctx context.Context, p *PluginState) error {
	if p.Config == nil {
		p.Config = map[string]any{}
	}
	if p.Source == "" {
		p.Source = SourceBuiltin
	}
	cfg, err := json.Marshal(p.Config)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO plugins(id, installed, enabled, priority, config, source, updated_ts) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET installed = excluded.installed, enabled = excluded.enabled, priority = excluded.priority,
			config = excluded.config, updated_ts = excluded.updated_ts`,
		p.ID, boolInt(p.Installed), boolInt(p.Enabled), p.Priority, string(cfg), p.Source, now())
	return err
}

// SavePluginPackage records a repository install/update. Existing user config
// and priority are preserved on update; new installs start enabled.
func (s *Store) SavePluginPackage(ctx context.Context, id string, repoID int64, version, sha, manifest string, priority int) error {
	t := now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugins(id, installed, enabled, priority, config, source, repo_id, version, sha256, manifest, installed_ts, load_error, updated_ts)
		VALUES (?, 1, 1, ?, '{}', 'repo', ?, ?, ?, ?, ?, '', ?)
		ON CONFLICT(id) DO UPDATE SET installed = 1, source = 'repo', repo_id = excluded.repo_id, version = excluded.version,
			sha256 = excluded.sha256, manifest = excluded.manifest, installed_ts = excluded.installed_ts, load_error = '', updated_ts = excluded.updated_ts`,
		id, priority, repoID, version, sha, manifest, t, t)
	return err
}

// SetPluginLoadError records (or clears) why an installed plugin failed to load.
func (s *Store) SetPluginLoadError(ctx context.Context, id, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugins SET load_error = ?, updated_ts = ? WHERE id = ?`, msg, now(), id)
	return err
}

// DeletePluginState removes a plugin row entirely (repository plugin uninstall).
func (s *Store) DeletePluginState(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM plugins WHERE id = ?`, id)
	return err
}
