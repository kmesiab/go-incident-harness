// Package store persists sanitized evidence in private SQLite files.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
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

func New(path string) (*Store, error)          { return open(path, false) }
func OpenReadOnly(path string) (*Store, error) { return open(path, true) }
func (s *Store) Close() error                  { return s.db.Close() }

func checkFiles(path string, readOnly bool) error {
	parent := filepath.Dir(path)
	if !readOnly {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return err
		}
	}
	canonical, err := filepath.EvalSymlinks(parent)
	dir, statErr := os.Stat(parent)
	if err != nil || statErr != nil || canonical != parent || dir.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe or unavailable database directory")
	}
	if !readOnly {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			err = f.Close()
		}
		if err != nil && !os.IsExist(err) {
			return err
		}
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		info, err := os.Lstat(path + suffix)
		if os.IsNotExist(err) {
			if suffix == "" {
				return ErrNotFound
			}
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("database must be a private regular file (0600)")
		}
	}
	return nil
}

func open(path string, readOnly bool) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty database path")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = checkFiles(path, readOnly); err != nil {
		return nil, err
	}
	q := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"
	if readOnly {
		q += "&mode=ro"
	} else {
		q += "&mode=rw&_txlock=immediate"
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: q}
	db, err := sql.Open(contract.StorageDriverSQLite, uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = initSchema(db, readOnly); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func initSchema(db *sql.DB, readOnly bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 0 && !readOnly {
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	} else if version != 1 {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	return tx.Commit()
}

func digest(p []byte) string { return fmt.Sprintf("%x", sha256.Sum256(p)) }
func (s *Store) Append(ctx context.Context, e contract.Event) error {
	if e.RunID == "" || e.Sequence < 1 || !e.Kind.Valid() || e.At.IsZero() || (e.Sequence == 1) != (e.Kind == contract.EventStarted) {
		return errors.New("invalid event")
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
		if _, err = tx.ExecContext(ctx, "INSERT INTO runs(id,started_at) VALUES(?,?)", e.RunID, e.At.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	// Reserve the next sequence in the same transaction as the payload.
	var seq int
	err = tx.QueryRowContext(ctx, `UPDATE runs SET last_sequence=last_sequence+1
 WHERE id=? AND status='running' AND last_sequence=? RETURNING last_sequence`, e.RunID, e.Sequence-1).Scan(&seq)
	if err != nil {
		return err
	}
	var evidence string
	if e.Result != nil {
		evidence = e.Result.EvidenceID
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events(run_id,sequence,kind,payload,sha256,evidence_id)
 VALUES(?,?,?,?,?,NULLIF(?,''))`, e.RunID, seq, e.Kind, p, digest(p), evidence)
	if err != nil {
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
	// Finalize only if every referenced evidence ID belongs to this run.
	var id string
	return s.db.QueryRowContext(ctx, `UPDATE runs SET status=?,result_json=?,report_sha256=?
 WHERE id=? AND status='running' AND NOT EXISTS (
 SELECT value FROM json_each(?, '$.evidence_ids') EXCEPT
 SELECT evidence_id FROM events WHERE run_id=runs.id
 ) RETURNING id`, r.Status, p, digest(p), r.RunID, string(p)).Scan(&id)
}

func (s *Store) Get(ctx context.Context, id string) (r contract.RunResult, err error) {
	var p []byte
	var hash sql.NullString
	err = s.db.QueryRowContext(ctx, "SELECT result_json,report_sha256 FROM runs WHERE id=?", id).Scan(&p, &hash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return r, ErrNotFound
	case err != nil:
		return r, err
	case len(p) == 0:
		return r, ErrIncomplete
	case digest(p) != hash.String:
		return r, errors.New("report digest mismatch")
	}
	if err = json.Unmarshal(p, &r); err == nil && r.RunID != id {
		err = errors.New("report run ID mismatch")
	}
	return r, err
}

func (s *Store) Events(ctx context.Context, id string) ([]contract.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT last_sequence,payload,sha256 FROM runs
 LEFT JOIN events ON runs.id=events.run_id WHERE runs.id=? ORDER BY sequence`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []contract.Event
	var count int
	for rows.Next() {
		var p []byte
		var hash string
		var e contract.Event
		if err = rows.Scan(&count, &p, &hash); err != nil {
			return nil, err
		}
		if digest(p) != hash {
			return nil, errors.New("event digest mismatch")
		}
		if json.Unmarshal(p, &e) != nil || e.RunID != id || e.Sequence != len(events)+1 {
			return nil, errors.New("invalid event or ordering")
		}
		events = append(events, e)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, ErrNotFound
	}
	if len(events) != count {
		return nil, errors.New("missing events")
	}
	return events, nil
}
