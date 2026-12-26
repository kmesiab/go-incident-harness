package application

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/memory"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return testConfigWithEnvironment(t, "")
}

func testConfigWithEnvironment(t *testing.T, settings string) config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "instructions.md"), []byte("trusted"), 0600); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "harness.yaml")
	yaml := `version: 1
agent: {model: test, api_key_env: APPLICATION_TEST_KEY, instructions: instructions.md}
environment: {image: incident:test, workspace: /workspace, shell: /bin/bash, network: none` + settings + `}
permissions: {mode: read-only}
limits: {timeout: 1m, max_iterations: 2}
memory: {driver: sqlite, path: run.db}
output: {format: markdown, directory: reports}
`
	if err := os.WriteFile(cfgFile, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestValidationAndReadOnlyUseCases(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Report(ctx, cfg.Memory, "missing"); err == nil {
		t.Fatal("accepted missing store")
	}
	if _, err := Replay(ctx, cfg.Memory, "missing"); err == nil {
		t.Fatal("accepted missing store")
	}
	if _, err := os.Stat(cfg.Memory.Path); !os.IsNotExist(err) {
		t.Fatalf("read-only operation created storage: %v", err)
	}
	db, err := memory.Open(cfg.Memory)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Append(ctx, contract.Event{RunID: "test", Sequence: 1, Kind: contract.EventStarted, Task: "test assignment", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, contract.RunResult{RunID: "test", Status: contract.StatusComplete, Report: "test report", StartedAt: now, FinishedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := Report(ctx, cfg.Memory, "test")
	if err != nil || report != "test report" {
		t.Fatalf("report = %q: %v", report, err)
	}
	events, err := Replay(ctx, cfg.Memory, "test")
	if err != nil || len(events) != 1 || events[0].Task != "test assignment" {
		t.Fatalf("events = %+v: %v", events, err)
	}
	if _, err := Report(ctx, cfg.Memory, "../test"); err == nil {
		t.Fatal("invalid run ID accepted")
	}
	if _, err := Replay(ctx, cfg.Memory, "../test"); err == nil {
		t.Fatal("invalid run ID accepted")
	}
}

func TestRunNotifiesBeforeExportAndExportsOnNotificationError(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APPLICATION_TEST_KEY", "synthetic-test-key")
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var notifiedID string
	notifyErr := errors.New("notification failed")
	run, err := svc.Run(context.Background(), RunRequest{
		Task: "test assignment",
		OnFinished: func(id, status string) error {
			notifiedID = id
			if status != string(contract.StatusIncomplete) {
				t.Errorf("status = %q", status)
			}
			if _, err := os.Stat(filepath.Join(cfg.Output.Directory, id+".md")); !os.IsNotExist(err) {
				t.Errorf("report existed before notification: %v", err)
			}
			return notifyErr
		},
	})
	if run.RunID == "" || run.RunID != notifiedID || !errors.Is(err, notifyErr) {
		t.Fatalf("run ID and notification error not preserved: %+v %v", run, err)
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Output.Directory, run.RunID+".md")); err != nil || string(b) != run.Report {
		t.Fatalf("export not attempted after notification failure: %q %v", b, err)
	}
}

func TestRunDoesNotExportUnfinalizedRecord(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APPLICATION_TEST_KEY", "synthetic-test-key")
	cfg.Repositories = []contract.Repository{{Name: "sample", URL: "https://example.com/repo", Revision: "main"}}
	db, err := memory.Open(cfg.Memory)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// A real SQLite trigger rejects only final persistence; started events
	// are still committed and can be replayed.
	raw, err := sql.Open("sqlite", cfg.Memory.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec("CREATE TRIGGER reject_final BEFORE UPDATE OF status ON runs BEGIN SELECT RAISE(ABORT, 'final write rejected'); END"); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var started, notified string
	run, err := svc.Run(context.Background(), RunRequest{
		Task:      "test assignment",
		OnStarted: func(id string) error { started = id; return nil },
		OnFinished: func(id, status string) error {
			notified = id
			if status != string(contract.StatusIncomplete) {
				t.Errorf("status = %q", status)
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "final record persistence failed") || run.Finalized || started == "" || notified != started || run.RunID != started {
		t.Fatalf("unfinalized run not reported accurately: %+v %q %q %v", run, started, notified, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Output.Directory, started+".md")); !os.IsNotExist(err) {
		t.Fatalf("exported unfinalized report: %v", err)
	}
	if _, err := Report(context.Background(), cfg.Memory, started); err == nil {
		t.Fatal("read an unfinalized report from database")
	}
	events, err := Replay(context.Background(), cfg.Memory, started)
	if err != nil || len(events) == 0 || events[0].Kind != contract.EventStarted || events[0].Metadata == nil {
		t.Fatalf("started metadata not recoverable: %+v %v", events, err)
	}
	meta := events[0].Metadata
	digest := sha256.Sum256([]byte(cfg.TrustedInstructions()))
	if meta.ModelID != cfg.Agent.Model || meta.OperatorInstructionsSHA256 != hex.EncodeToString(digest[:]) ||
		meta.Timeout != cfg.Limits.Timeout || meta.MaxIterations != cfg.Limits.MaxIterations ||
		meta.MaxTokens != cfg.Limits.MaxTokens || meta.MaxOutputBytes != cfg.Limits.MaxOutputBytes ||
		meta.WorkspaceScratchMiB != contract.DefaultWorkspaceScratchMiB || meta.TmpScratchMiB != contract.DefaultTmpScratchMiB ||
		meta.ConfiguredImage != cfg.Environment.Image || len(meta.Repositories) != 1 ||
		meta.Repositories[0].Name != "sample" || meta.Repositories[0].Revision != "main" {
		t.Fatalf("unexpected launch metadata: %+v", meta)
	}
}
