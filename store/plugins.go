package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// PluginState is the persisted install/enable/config state of a plugin.
type PluginState struct {
	ID        string         `json:"id"`
	Installed bool           `json:"installed"`
	Enabled   bool           `json:"enabled"`
	Priority  int            `json:"priority"`
	Config    map[string]any `json:"config"`
}

// ListPluginStates returns all persisted plugin states keyed by id.
func (s *Store) ListPluginStates(ctx context.Context) (map[string]*PluginState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, installed, enabled, priority, config FROM plugins`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*PluginState{}
	for rows.Next() {
		var p PluginState
		var inst, en int
		var cfg string
		if err := rows.Scan(&p.ID, &inst, &en, &p.Priority, &cfg); err != nil {
			return nil, err
		}
		p.Installed, p.Enabled = inst == 1, en == 1
		p.Config = map[string]any{}
		_ = json.Unmarshal([]byte(cfg), &p.Config)
		out[p.ID] = &p
	}
	return out, rows.Err()
}

// GetPluginState returns the state for one plugin.
func (s *Store) GetPluginState(ctx context.Context, id string) (*PluginState, error) {
	var p PluginState
	var inst, en int
	var cfg string
	err := s.db.QueryRowContext(ctx, `SELECT id, installed, enabled, priority, config FROM plugins WHERE id = ?`, id).Scan(&p.ID, &inst, &en, &p.Priority, &cfg)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.Installed, p.Enabled = inst == 1, en == 1
	p.Config = map[string]any{}
	_ = json.Unmarshal([]byte(cfg), &p.Config)
	return &p, nil
}

// SavePluginState upserts a plugin state.
func (s *Store) SavePluginState(ctx context.Context, p *PluginState) error {
	if p.Config == nil {
		p.Config = map[string]any{}
	}
	cfg, err := json.Marshal(p.Config)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO plugins(id, installed, enabled, priority, config, updated_ts) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET installed = excluded.installed, enabled = excluded.enabled, priority = excluded.priority,
			config = excluded.config, updated_ts = excluded.updated_ts`,
		p.ID, boolInt(p.Installed), boolInt(p.Enabled), p.Priority, string(cfg), now())
	return err
}
