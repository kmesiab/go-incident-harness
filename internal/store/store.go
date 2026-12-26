// Package store persists sanitized incident evidence in a private SQLite database.
// The operator must secure the database directory and backups. This is not a
// tamper-proof audit log: digests detect accidental corruption, not an attacker
// who can rewrite both the database and its hashes.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

var ErrNotFound = errors.New("run or evidence not found")
var ErrIncomplete = errors.New("run is not finished")

type Store struct{ db *sql.DB }

var _ contract.Store = (*Store)(nil)

// New opens the database, applying transactional schema migrations. A single
// connection serializes local writes; SQLite coordinates independent processes.
func New(path string) (*Store, error) { return open(path, false) }

// OpenReadOnly opens an existing database without schema changes or creation.
func OpenReadOnly(path string) (*Store, error) { return open(path, true) }

func open(path string, readOnly bool) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty database path")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(path)
	if !readOnly {
		if err = os.MkdirAll(parent, 0700); err != nil {
			return nil, err
		}
	}
	canonical, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	if canonical != parent {
		return nil, errors.New("database directory may not contain symlinks")
	}
	info, err := os.Stat(parent)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("database directory is group/world writable")
	}
	if info, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if readOnly {
			return nil, ErrNotFound
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e != nil && !errors.Is(e, os.ErrExist) {
			return nil, e
		}
		if f != nil {
			if e = f.Close(); e != nil {
				return nil, e
			}
		}
	} else if err != nil {
		return nil, err
	}
	info, err = os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("database must be a private regular file (0600)")
	}
	// Reject unsafe SQLite sidecars before SQLite opens them.
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if i, e := os.Lstat(path + suffix); e == nil {
			if !i.Mode().IsRegular() || i.Mode().Perm()&0077 != 0 {
				return nil, errors.New("unsafe database sidecar")
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
	}
	uri := url.URL{Scheme: "file", Path: path}
	q := uri.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(FULL)")
	if readOnly {
		q.Set("mode", "ro")
	} else {
		q.Set("_txlock", "immediate")
	}
	uri.RawQuery = q.Encode()
	db, err := sql.Open(contract.StorageDriverSQLite, uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if readOnly {
		var v int
		err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
		if err == nil && v != 1 {
			err = fmt.Errorf("unsupported database schema version %d", v)
		}
	} else {
		err = migrate(ctx, db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}
func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	switch v {
	case 0:
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	case 1:
	default:
		return fmt.Errorf("unsupported database schema version %d", v)
	}
	return tx.Commit()
}
func (s *Store) Close() error  { return s.db.Close() }
func digest(p []byte) string   { v := sha256.Sum256(p); return hex.EncodeToString(v[:]) }
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func (s *Store) Append(ctx context.Context, e contract.Event) error {
	if e.RunID == "" || e.Sequence < 1 || !e.Kind.Valid() || e.At.IsZero() {
		return errors.New("invalid event")
	}
	if (e.Sequence == 1) != (e.Kind == contract.EventStarted) {
		return errors.New("only the first event may start a run")
	}
	p, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", contract.ErrAppendNotStarted, err)
	}
	defer tx.Rollback()
	if e.Sequence == 1 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO runs(id,started_at) VALUES(?,?)`, e.RunID, stamp(e.At)); err != nil {
			return err
		}
	}
	var n int
	var status contract.RunStatus
	if err = tx.QueryRowContext(ctx, `SELECT last_sequence,status FROM runs WHERE id=?`, e.RunID).Scan(&n, &status); err != nil {
		return err
	}
	if status != contract.StatusRunning || e.Sequence != n+1 {
		return errors.New("event sequence mismatch or run already finalized")
	}
	var evidence any
	if e.Result != nil && e.Result.EvidenceID != "" {
		evidence = e.Result.EvidenceID
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO events(run_id,sequence,kind,payload,sha256,evidence_id) VALUES(?,?,?,?,?,?)`, e.RunID, e.Sequence, e.Kind, p, digest(p), evidence); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE runs SET last_sequence=? WHERE id=?`, e.Sequence, e.RunID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Finish(ctx context.Context, r contract.RunResult) error {
	if r.RunID == "" || !r.Status.Terminal() || r.FinishedAt.IsZero() {
		return errors.New("invalid final result")
	}
	p, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range r.EvidenceIDs {
		var n int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE run_id=? AND evidence_id=?`, r.RunID, id).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("final report references unknown evidence")
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE runs SET status=?,result_json=?,report_sha256=? WHERE id=? AND status=?`, r.Status, p, digest(p), r.RunID, contract.StatusRunning)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("run missing or already finalized")
	}
	return tx.Commit()
}
func (s *Store) Get(ctx context.Context, id string) (contract.RunResult, error) {
	var r contract.RunResult
	var p []byte
	var h sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT result_json,report_sha256 FROM runs WHERE id=?`, id).Scan(&p, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if len(p) == 0 {
		return r, ErrIncomplete
	}
	if digest(p) != h.String {
		return r, errors.New("report digest mismatch")
	}
	err = json.Unmarshal(p, &r)
	if r.RunID != id && err == nil {
		err = errors.New("report run ID mismatch")
	}
	return r, err
}
func decode(p []byte, h string) (contract.Event, error) {
	var e contract.Event
	if digest(p) != h {
		return e, errors.New("event digest mismatch")
	}
	err := json.Unmarshal(p, &e)
	return e, err
}
func (s *Store) Events(ctx context.Context, id string) ([]contract.Event, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT last_sequence FROM runs WHERE id=?`, id).Scan(&count); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT payload,sha256 FROM events WHERE run_id=? AND sequence<=? ORDER BY sequence`, id, count)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]contract.Event, 0)
	for rows.Next() {
		var p []byte
		var h string
		if err = rows.Scan(&p, &h); err != nil {
			return nil, err
		}
		e, err := decode(p, h)
		if err != nil {
			return nil, err
		}
		if e.RunID != id || e.Sequence != len(result)+1 {
			return nil, errors.New("event ordering mismatch")
		}
		result = append(result, e)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(result) != count {
		return nil, errors.New("missing events")
	}
	return result, nil
}
