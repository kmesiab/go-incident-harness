package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestMemoryService(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	cfg := config.Memory{Driver: contract.StorageDriverSQLite, Path: path}
	if mem, err := OpenReadOnly(cfg); err == nil || mem != nil {
		t.Fatal("read-only accepted missing database")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("read-only created database")
	}
	mem, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	if err := mem.Append(ctx, contract.Event{RunID: "test", Sequence: 1, Kind: contract.EventStarted, At: now, Task: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.Finish(ctx, contract.RunResult{RunID: "test", Status: contract.StatusComplete, Report: "report", StartedAt: now, FinishedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := mem.Append(ctx, contract.Event{RunID: "running", Sequence: 1, Kind: contract.EventStarted, At: now, Task: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	r, err := ro.Get(ctx, "test")
	if err != nil || r.Report != "report" {
		t.Fatalf("%+v %v", r, err)
	}
	events, err := ro.Events(ctx, "test")
	if err != nil || len(events) != 1 {
		t.Fatalf("%+v %v", events, err)
	}
	// OpenReadOnly's static Reader contract exposes only retrieval and Close.
	// The SQLite-level mutation denial is exercised in store.TestReadOnly.
	if events, err := ro.Events(ctx, "running"); err != nil || len(events) != 1 {
		t.Fatalf("expected existing running record: %+v %v", events, err)
	}
	if _, err := ro.Get(ctx, "running"); err == nil || err.Error() != "run is not finished" {
		t.Fatalf("expected unfinished record, got %v", err)
	}
	if _, err := Open(config.Memory{Driver: "unknown", Path: path}); err == nil {
		t.Fatal("unsupported driver accepted")
	}
}
