package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// LibrarySettings configures the watch folder scanner and output routing.
type LibrarySettings struct {
	SourceDir           string           `json:"source_dir"`
	DestDir             string           `json:"dest_dir"`
	ScanIntervalMinutes int              `json:"scan_interval_minutes"`
	MinFileAgeSeconds   int              `json:"min_file_age_seconds"`
	DeleteSource        bool             `json:"delete_source"`
	MaxAttempts         int              `json:"max_attempts"`
	ResolutionFilter    ResolutionFilter `json:"resolution_filter"`
	HighResNodes        HighResNodes     `json:"high_res_nodes"`
}

// ResolutionFilter limits library search by FFprobe video stream dimensions.
// A file is "high resolution" when height >= MinHeight OR width >= MinWidth.
type ResolutionFilter struct {
	Enabled   bool `json:"enabled"`
	MinHeight int  `json:"min_height"`
	MinWidth  int  `json:"min_width"`
}

// HighResNodes restricts which nodes may claim high-resolution jobs.
type HighResNodes struct {
	Enabled      bool     `json:"enabled"`
	AllowedNodes []string `json:"allowed_nodes"`
}

// IsHighRes reports whether the dimensions meet the configured threshold.
func (f ResolutionFilter) IsHighRes(width, height int) bool {
	return (f.MinHeight > 0 && height >= f.MinHeight) || (f.MinWidth > 0 && width >= f.MinWidth)
}

// NodeMayClaimHighRes reports whether nodeID is permitted to take high-res jobs.
func (h HighResNodes) NodeMayClaimHighRes(nodeID string) bool {
	if !h.Enabled {
		return true
	}
	for _, id := range h.AllowedNodes {
		if id == nodeID {
			return true
		}
	}
	return false
}

// DefaultLibrarySettings matches the paths used by the Docker image.
func DefaultLibrarySettings() LibrarySettings {
	return LibrarySettings{
		SourceDir:           "/media/files",
		DestDir:             "/media/movies",
		ScanIntervalMinutes: 15,
		MinFileAgeSeconds:   60,
		MaxAttempts:         3,
		ResolutionFilter:    ResolutionFilter{Enabled: false, MinHeight: 1080, MinWidth: 1920},
		HighResNodes:        HighResNodes{Enabled: false, AllowedNodes: []string{}},
	}
}

const keyLibrary = "library"

// GetJSON loads a JSON setting into dst. It returns false if the key is unset.
func (s *Store) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), dst)
}

// SetJSON stores v as JSON under key.
func (s *Store) SetJSON(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key, value, updated_ts) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_ts = excluded.updated_ts`, key, string(b), now())
	return err
}

// Library returns library settings merged over defaults.
func (s *Store) Library(ctx context.Context) (LibrarySettings, error) {
	ls := DefaultLibrarySettings()
	if _, err := s.GetJSON(ctx, keyLibrary, &ls); err != nil {
		return ls, err
	}
	if ls.HighResNodes.AllowedNodes == nil {
		ls.HighResNodes.AllowedNodes = []string{}
	}
	if ls.MaxAttempts <= 0 {
		ls.MaxAttempts = 3
	}
	return ls, nil
}

// SetLibrary persists library settings and re-flags queued jobs against the
// (possibly changed) high-resolution threshold.
func (s *Store) SetLibrary(ctx context.Context, ls LibrarySettings) error {
	if err := s.SetJSON(ctx, keyLibrary, ls); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET high_res = CASE WHEN (? > 0 AND height >= ?) OR (? > 0 AND width >= ?) THEN 1 ELSE 0 END
		WHERE status = 'queued' AND (width > 0 OR height > 0)`,
		ls.ResolutionFilter.MinHeight, ls.ResolutionFilter.MinHeight, ls.ResolutionFilter.MinWidth, ls.ResolutionFilter.MinWidth)
	return err
}
