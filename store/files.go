package store

import (
	"context"
	"database/sql"
	"errors"
)

// LibraryFile is a file discovered by the scanner.
type LibraryFile struct {
	ID         int64   `json:"id"`
	Path       string  `json:"path"`
	Size       int64   `json:"size"`
	MTime      int64   `json:"mtime"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Codec      string  `json:"codec"`
	Duration   float64 `json:"duration"`
	Probe      string  `json:"-"`
	ProbeError string  `json:"probe_error"`
	Status     string  `json:"status"`
	Reason     string  `json:"reason"`
}

const fileCols = `id, path, size, mtime, width, height, codec, duration, probe, probe_error, status, reason`

// GetFileByPath returns the record for path.
func (s *Store) GetFileByPath(ctx context.Context, path string) (*LibraryFile, error) {
	var f LibraryFile
	err := s.db.QueryRowContext(ctx, `SELECT `+fileCols+` FROM library_files WHERE path = ?`, path).
		Scan(&f.ID, &f.Path, &f.Size, &f.MTime, &f.Width, &f.Height, &f.Codec, &f.Duration, &f.Probe, &f.ProbeError, &f.Status, &f.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &f, err
}

// UpsertFile inserts or updates a file record, setting f.ID.
func (s *Store) UpsertFile(ctx context.Context, f *LibraryFile) error {
	t := now()
	err := s.db.QueryRowContext(ctx, `INSERT INTO library_files(path, size, mtime, width, height, codec, duration, probe, probe_error, status, reason, created_ts, updated_ts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET size = excluded.size, mtime = excluded.mtime, width = excluded.width, height = excluded.height,
			codec = excluded.codec, duration = excluded.duration, probe = excluded.probe, probe_error = excluded.probe_error,
			status = excluded.status, reason = excluded.reason, updated_ts = excluded.updated_ts
		RETURNING id`,
		f.Path, f.Size, f.MTime, f.Width, f.Height, f.Codec, f.Duration, f.Probe, f.ProbeError, f.Status, f.Reason, t, t).Scan(&f.ID)
	return err
}

// SetFileStatus updates the status of a file record.
func (s *Store) SetFileStatus(ctx context.Context, id int64, status, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE library_files SET status = ?, reason = ?, updated_ts = ? WHERE id = ?`, status, reason, now(), id)
	return err
}

// FileCounts returns the number of library files per status.
func (s *Store) FileCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM library_files GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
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

// ListProblemFiles returns files the scanner could not process (e.g. ffprobe
// failures), which never became jobs but must still be visible.
func (s *Store) ListProblemFiles(ctx context.Context, limit int) ([]*LibraryFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileCols+` FROM library_files WHERE status = 'failed' AND probe_error != '' ORDER BY updated_ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*LibraryFile{}
	for rows.Next() {
		var f LibraryFile
		if err := rows.Scan(&f.ID, &f.Path, &f.Size, &f.MTime, &f.Width, &f.Height, &f.Codec, &f.Duration, &f.Probe, &f.ProbeError, &f.Status, &f.Reason); err != nil {
			return nil, err
		}
		out = append(out, &f)
	}
	return out, rows.Err()
}
