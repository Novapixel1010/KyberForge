package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// PluginRepo is a configured plugin repository.
type PluginRepo struct {
	ID            int64    `json:"id"`
	URL           string   `json:"url"`
	Name          string   `json:"name"`
	IsDefault     bool     `json:"is_default"`
	Status        string   `json:"status"`
	LastError     string   `json:"last_error"`
	Warnings      []string `json:"warnings"`
	PluginCount   int      `json:"plugin_count"`
	IndexJSON     string   `json:"-"`
	LastSyncedTS  int64    `json:"last_synced_ts"`
	LastAttemptTS int64    `json:"last_attempt_ts"`
	CreatedTS     int64    `json:"created_ts"`
}

const repoCols = `id, url, name, is_default, status, last_error, warnings, plugin_count, index_json, last_synced_ts, last_attempt_ts, created_ts`

// ErrDuplicate is returned when a unique value already exists.
var ErrDuplicate = errors.New("already exists")

func scanRepo(row interface{ Scan(...any) error }) (*PluginRepo, error) {
	var r PluginRepo
	var def int
	var warn string
	err := row.Scan(&r.ID, &r.URL, &r.Name, &def, &r.Status, &r.LastError, &warn, &r.PluginCount, &r.IndexJSON, &r.LastSyncedTS, &r.LastAttemptTS, &r.CreatedTS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.IsDefault = def == 1
	r.Warnings = []string{}
	_ = json.Unmarshal([]byte(warn), &r.Warnings)
	return &r, nil
}

// ListRepos returns repositories, default first.
func (s *Store) ListRepos(ctx context.Context) ([]*PluginRepo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+repoCols+` FROM plugin_repos ORDER BY is_default DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PluginRepo{}
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRepo returns one repository.
func (s *Store) GetRepo(ctx context.Context, id int64) (*PluginRepo, error) {
	return scanRepo(s.db.QueryRowContext(ctx, `SELECT `+repoCols+` FROM plugin_repos WHERE id = ?`, id))
}

// AddRepo inserts a repository URL.
func (s *Store) AddRepo(ctx context.Context, url string, isDefault bool) (*PluginRepo, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO plugin_repos(url, is_default, created_ts) VALUES (?, ?, ?) RETURNING id`, url, boolInt(isDefault), now()).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrDuplicate
		}
		return nil, err
	}
	return s.GetRepo(ctx, id)
}

// EnsureDefaultRepo makes url the (single) default repository.
func (s *Store) EnsureDefaultRepo(ctx context.Context, url string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE plugin_repos SET is_default = 0 WHERE is_default = 1 AND url != ?`, url); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugin_repos(url, is_default, created_ts) VALUES (?, 1, ?) ON CONFLICT(url) DO UPDATE SET is_default = 1`, url, now())
	return err
}

// SaveRepoSync stores the outcome of a refresh. On error the previous index is kept
// so already-listed plugins stay installable.
func (s *Store) SaveRepoSync(ctx context.Context, id int64, name, indexJSON string, count int, warnings []string, syncErr string) error {
	if warnings == nil {
		warnings = []string{}
	}
	w, _ := json.Marshal(warnings)
	t := now()
	if syncErr != "" {
		_, err := s.db.ExecContext(ctx, `UPDATE plugin_repos SET status = 'error', last_error = ?, warnings = ?, last_attempt_ts = ? WHERE id = ?`, syncErr, string(w), t, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_repos SET status = 'ok', last_error = '', name = ?, index_json = ?, plugin_count = ?, warnings = ?,
		last_synced_ts = ?, last_attempt_ts = ? WHERE id = ?`, name, indexJSON, count, string(w), t, t, id)
	return err
}

// DeleteRepo removes a non-default repository.
func (s *Store) DeleteRepo(ctx context.Context, id int64) error {
	r, err := s.GetRepo(ctx, id)
	if err != nil {
		return err
	}
	if r.IsDefault {
		return errors.New("the official default repository cannot be removed")
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM plugin_repos WHERE id = ?`, id)
	return err
}
