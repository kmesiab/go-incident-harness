package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func event(id string, n int) contract.Event {
	kind := contract.EventInventory
	if n == 1 {
		kind = contract.EventStarted
	}
	return contract.Event{RunID: id, Sequence: n, At: time.Now(), Kind: kind}
}
func TestReconstruct(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	first := event("r", 1)
	if err = s.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Get(ctx, "r"); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("%v", err)
	}
	second := event("r", 2)
	second.Kind = "result"
	second.Result = &contract.Result{Stdout: "known failure", EvidenceID: "e1"}
	if err = s.Append(ctx, second); err != nil {
		t.Fatal(err)
	}
	r := contract.RunResult{RunID: "r", Status: "complete", Report: "# Report\nEvidence e1", EvidenceIDs: []string{"e1"}, StartedAt: first.At, FinishedAt: time.Now()}
	if err = s.Finish(ctx, r); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(ctx, "r")
	if err != nil || got.Report != r.Report || got.Status != contract.StatusComplete {
		t.Fatalf("%+v, %v", got, err)
	}
	es, err := s.Events(ctx, "r")
	if err != nil || len(es) != 2 || es[1].Sequence != 2 || es[1].Result == nil || es[1].Result.Stdout != "known failure" || es[1].Result.EvidenceID != "e1" {
		t.Fatalf("%+v %v", es, err)
	}
	if err = s.Append(ctx, event("r", 3)); err == nil {
		t.Fatal("post-finish append succeeded")
	}
	if err = s.Finish(ctx, r); err == nil {
		t.Fatal("duplicate finish succeeded")
	}
	if mode, _ := os.Stat(path); mode.Mode().Perm() != 0600 {
		t.Fatal(mode.Mode())
	}
}
func TestInvalidAppendAndFinishRollback(t *testing.T) {
	ctx := context.Background()
	s, err := New(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Append(ctx, event("r", 1)); err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, event("r", 3)); err == nil {
		t.Fatal("gap accepted")
	}
	if err = s.Append(ctx, event("r", 2)); err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, event("r", 2)); err == nil {
		t.Fatal("duplicate accepted")
	}
	if err = s.Finish(ctx, contract.RunResult{RunID: "r", Status: "complete", FinishedAt: time.Now(), EvidenceIDs: []string{"missing"}}); err == nil {
		t.Fatal("unknown evidence accepted")
	}
	if err = s.Append(ctx, event("r", 3)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Events(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
func TestConcurrentRuns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := a
			if i%2 == 0 {
				s = b
			}
			id := fmt.Sprint(i)
			for n := 1; n <= 8; n++ {
				if err := s.Append(ctx, event(id, n)); err != nil {
					t.Error(err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 12; i++ {
		id := fmt.Sprint(i)
		events, err := a.Events(ctx, id)
		if err != nil || len(events) != 8 {
			t.Fatalf("run %s: events %+v, err %v", id, events, err)
		}
		for j, e := range events {
			if e.RunID != id || e.Sequence != j+1 {
				t.Fatalf("run %s: unexpected event %+v", id, e)
			}
		}
	}
}
func TestCorruptionAndVersion(t *testing.T) {
	ctx := context.Background()
	t.Run("corrupted event", func(t *testing.T) {
		s, err := New(filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Append(ctx, event("r", 1)); err != nil {
			t.Fatal(err)
		}
		if events, err := s.Events(ctx, "r"); err != nil || len(events) != 1 {
			t.Fatalf("valid event unreadable: %+v %v", events, err)
		}
		if _, err := s.db.Exec("UPDATE events SET payload='{}'"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Events(ctx, "r"); err == nil || err.Error() != "event digest mismatch" {
			t.Fatalf("expected event digest mismatch, got %v", err)
		}
	})
	t.Run("future version", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "db")
		s, err := New(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("PRAGMA user_version=99"); err != nil {
			s.Close()
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err := New(path); err == nil {
			s.Close()
			t.Fatal("future version opened")
		} else if err.Error() != "unsupported database schema version 99" {
			t.Fatalf("expected schema version rejection, got %v", err)
		}
	})
}
func TestUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reject := func(path, reason string) {
		t.Helper()
		if opened, err := New(path); err == nil {
			opened.Close()
			t.Fatalf("accepted %s", path)
		} else if err.Error() != reason {
			t.Fatalf("%s: expected %q, got %v", path, reason, err)
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	reject(path, "database must be a private regular file (0600)")
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	// Restoring file mode must restore usability before testing the symlink.
	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	reject(link, "database must be a private regular file (0600)")
	corrupt := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := New(corrupt); err == nil {
		s.Close()
		t.Fatal("corrupt database accepted")
	} else if !strings.Contains(err.Error(), "file is not a database") {
		t.Fatalf("expected corrupt SQLite file error, got %v", err)
	}
}

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	if _, err := OpenReadOnly(path); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read only created a file")
	}
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, event("r", 1)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if es, err := s.Events(ctx, "r"); err != nil || len(es) != 1 {
		t.Fatalf("%+v %v", es, err)
	}
	if err = s.Append(ctx, event("r", 2)); err == nil || !strings.Contains(err.Error(), "readonly database") {
		t.Fatalf("expected read-only database error, got %v", err)
	}
	if err = s.Finish(ctx, contract.RunResult{RunID: "r", Status: contract.StatusComplete, FinishedAt: time.Now()}); err == nil || !strings.Contains(err.Error(), "readonly database") {
		t.Fatalf("expected read-only database error, got %v", err)
	}
	if events, err := s.Events(ctx, "r"); err != nil || len(events) != 1 {
		t.Fatalf("read-only writes altered events: %+v %v", events, err)
	}
	if _, err := s.Get(ctx, "r"); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("expected unfinished record after rejected finish, got %v", err)
	}
}

func TestLifecycleVocabulary(t *testing.T) {
	ctx := context.Background()
	s, err := New(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := event("r", 1)
	for _, kind := range []contract.EventKind{contract.EventInventory, "unknown"} {
		invalid := first
		invalid.Kind = kind
		if err := s.Append(ctx, invalid); err == nil {
			t.Fatalf("accepted malformed first event %q", kind)
		}
		if _, err := s.Events(ctx, "r"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("invalid event created a record: %v", err)
		}
	}
	if err := s.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []contract.EventKind{contract.EventStarted, "unknown"} {
		invalid := event("r", 2)
		invalid.Kind = kind
		if err := s.Append(ctx, invalid); err == nil {
			t.Fatalf("accepted malformed subsequent event %q", kind)
		}
		events, err := s.Events(ctx, "r")
		if err != nil || len(events) != 1 {
			t.Fatalf("invalid event modified run: %+v %v", events, err)
		}
	}
	for _, status := range []contract.RunStatus{contract.StatusRunning, "unknown", ""} {
		if err := s.Finish(ctx, contract.RunResult{RunID: "r", Status: status, FinishedAt: time.Now()}); err == nil {
			t.Fatalf("accepted malformed status %q", status)
		}
		if _, err := s.Get(ctx, "r"); !errors.Is(err, ErrIncomplete) {
			t.Fatalf("invalid status finalized run: %v", err)
		}
	}
	if err := s.Append(ctx, event("r", 2)); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, contract.RunResult{RunID: "r", Status: contract.StatusIncomplete, FinishedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "r")
	if err != nil || got.Status != contract.StatusIncomplete {
		t.Fatalf("valid terminal state failed: %+v %v", got, err)
	}
}

func TestRunMetadataRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := event("metadata", 1)
	first.Metadata = &contract.RunMetadata{
		ModelID: "fixture-model", OperatorInstructionsSHA256: strings.Repeat("a", 64),
		Timeout: time.Minute, MaxIterations: 10, MaxTokens: 200, MaxOutputBytes: 1024,
		ConfiguredImage: "fixture-image:local",
		Repositories:    []contract.ConfiguredRevision{{Name: "repo", Revision: "main"}},
	}
	if err := s.Append(ctx, first); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, first.RunID)
	if err != nil || len(events) != 1 || !reflect.DeepEqual(events[0].Metadata, first.Metadata) {
		t.Fatalf("launch metadata did not round trip: %+v %v", events, err)
	}
	historical := event("historical", 1)
	if err := s.Append(ctx, historical); err != nil {
		t.Fatal(err)
	}
	events, err = s.Events(ctx, historical.RunID)
	if err != nil || len(events) != 1 || events[0].Metadata != nil {
		t.Fatalf("event without metadata did not round trip: %+v %v", events, err)
	}
}
