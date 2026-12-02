-- Key/value settings, values are JSON documents.
CREATE TABLE settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_ts INTEGER NOT NULL
);

-- Worker nodes. The coordinator's own embedded node has is_local = 1.
CREATE TABLE nodes (
  id              TEXT PRIMARY KEY,
  name            TEXT NOT NULL,
  is_local        INTEGER NOT NULL DEFAULT 0,
  key_hash        TEXT NOT NULL DEFAULT '',
  hardware        TEXT NOT NULL DEFAULT '{}',
  version         TEXT NOT NULL DEFAULT '',
  address         TEXT NOT NULL DEFAULT '',
  workers_enabled INTEGER NOT NULL DEFAULT 1,
  worker_count    INTEGER NOT NULL DEFAULT 1,
  active_workers  INTEGER NOT NULL DEFAULT 0,
  created_ts      INTEGER NOT NULL,
  paired_ts       INTEGER NOT NULL DEFAULT 0,
  last_seen_ts    INTEGER NOT NULL DEFAULT 0
);

-- One-time pairing tokens used by the node onboarding flow.
CREATE TABLE pairing_tokens (
  id            TEXT PRIMARY KEY,
  token_hash    TEXT NOT NULL UNIQUE,
  name_hint     TEXT NOT NULL DEFAULT '',
  repair_node   TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL DEFAULT 'pending', -- pending | handshake | verified | expired
  node_id       TEXT NOT NULL DEFAULT '',
  message       TEXT NOT NULL DEFAULT '',
  created_ts    INTEGER NOT NULL,
  expires_ts    INTEGER NOT NULL,
  handshake_ts  INTEGER NOT NULL DEFAULT 0,
  verified_ts   INTEGER NOT NULL DEFAULT 0
);

-- Files discovered by the library scanner, with their FFprobe data.
CREATE TABLE library_files (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  path        TEXT NOT NULL UNIQUE,
  size        INTEGER NOT NULL DEFAULT 0,
  mtime       INTEGER NOT NULL DEFAULT 0,
  width       INTEGER NOT NULL DEFAULT 0,
  height      INTEGER NOT NULL DEFAULT 0,
  codec       TEXT NOT NULL DEFAULT '',
  duration    REAL NOT NULL DEFAULT 0,
  probe       TEXT NOT NULL DEFAULT '',
  probe_error TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT 'new', -- new | queued | done | filtered | ignored | failed
  reason      TEXT NOT NULL DEFAULT '',
  created_ts  INTEGER NOT NULL,
  updated_ts  INTEGER NOT NULL
);

-- Work items. A job is leased to exactly one worker on one node at a time.
CREATE TABLE jobs (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  file_id            INTEGER NOT NULL DEFAULT 0,
  source_path        TEXT NOT NULL,
  rel_path           TEXT NOT NULL,
  plugin_id          TEXT NOT NULL,
  status             TEXT NOT NULL DEFAULT 'queued', -- queued | running | completed | failed | cancelled
  stage              TEXT NOT NULL DEFAULT 'queued',
  progress           REAL NOT NULL DEFAULT 0,
  eta_seconds        INTEGER NOT NULL DEFAULT -1,
  high_res           INTEGER NOT NULL DEFAULT 0,
  width              INTEGER NOT NULL DEFAULT 0,
  height             INTEGER NOT NULL DEFAULT 0,
  duration           REAL NOT NULL DEFAULT 0,
  size               INTEGER NOT NULL DEFAULT 0,
  node_id            TEXT NOT NULL DEFAULT '',
  node_name          TEXT NOT NULL DEFAULT '',
  worker_id          TEXT NOT NULL DEFAULT '',
  lease_expires_ts   INTEGER NOT NULL DEFAULT 0,
  attempts           INTEGER NOT NULL DEFAULT 0,
  max_attempts       INTEGER NOT NULL DEFAULT 3,
  cancel_requested   INTEGER NOT NULL DEFAULT 0,
  error              TEXT NOT NULL DEFAULT '',
  log_tail           TEXT NOT NULL DEFAULT '',
  output_path        TEXT NOT NULL DEFAULT '',
  output_size        INTEGER NOT NULL DEFAULT 0,
  note               TEXT NOT NULL DEFAULT '',
  created_ts         INTEGER NOT NULL,
  started_ts         INTEGER NOT NULL DEFAULT 0,
  progress_start_ts  INTEGER NOT NULL DEFAULT 0,
  finished_ts        INTEGER NOT NULL DEFAULT 0,
  updated_ts         INTEGER NOT NULL
);
CREATE INDEX idx_jobs_status ON jobs(status, id);
CREATE INDEX idx_jobs_file ON jobs(file_id);

-- Structured, per-job event log shown in the UI log drawer.
CREATE TABLE job_events (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id  INTEGER NOT NULL,
  ts      INTEGER NOT NULL,
  level   TEXT NOT NULL,
  node_id TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL
);
CREATE INDEX idx_job_events_job ON job_events(job_id, id);

-- Installed task plugins and their configuration.
CREATE TABLE plugins (
  id         TEXT PRIMARY KEY,
  installed  INTEGER NOT NULL DEFAULT 0,
  enabled    INTEGER NOT NULL DEFAULT 0,
  priority   INTEGER NOT NULL DEFAULT 100,
  config     TEXT NOT NULL DEFAULT '{}',
  updated_ts INTEGER NOT NULL
);
