CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  started_at TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'running',
  last_sequence INTEGER NOT NULL DEFAULT 0,
  result_json BLOB,
  report_sha256 TEXT
);
CREATE TABLE events (
  run_id TEXT NOT NULL REFERENCES runs(id),
  sequence INTEGER NOT NULL CHECK(sequence > 0),
  kind TEXT NOT NULL,
  payload BLOB NOT NULL,
  sha256 TEXT NOT NULL,
  evidence_id TEXT,
  PRIMARY KEY(run_id, sequence),
  UNIQUE(run_id, evidence_id)
);
PRAGMA user_version=1;
