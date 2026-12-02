-- Plugin repositories (Unmanic-style repo.json indexes).
CREATE TABLE plugin_repos (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  url            TEXT NOT NULL UNIQUE,
  name           TEXT NOT NULL DEFAULT '',
  is_default     INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL DEFAULT 'pending', -- pending | ok | error
  last_error     TEXT NOT NULL DEFAULT '',
  warnings       TEXT NOT NULL DEFAULT '[]',
  plugin_count   INTEGER NOT NULL DEFAULT 0,
  index_json     TEXT NOT NULL DEFAULT '',
  last_synced_ts INTEGER NOT NULL DEFAULT 0,
  last_attempt_ts INTEGER NOT NULL DEFAULT 0,
  created_ts     INTEGER NOT NULL
);

-- Package metadata for plugins installed from a repository.
ALTER TABLE plugins ADD COLUMN source TEXT NOT NULL DEFAULT 'builtin'; -- builtin | repo
ALTER TABLE plugins ADD COLUMN repo_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugins ADD COLUMN version TEXT NOT NULL DEFAULT '';
ALTER TABLE plugins ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE plugins ADD COLUMN manifest TEXT NOT NULL DEFAULT '';
ALTER TABLE plugins ADD COLUMN installed_ts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plugins ADD COLUMN load_error TEXT NOT NULL DEFAULT '';
