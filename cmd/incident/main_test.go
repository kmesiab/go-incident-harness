package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/application"
)

func TestCLIConfigurationBoundary(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	for _, args := range [][]string{
		{"run", "--config", missing, "--task", "investigate"},
		{"report", "--config", missing, "--run-id", "run1"},
	} {
		var out bytes.Buffer
		err := execute(context.Background(), args, &out, &bytes.Buffer{})
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Path != missing {
			t.Fatalf("%v: expected missing configuration %q, got %v", args, missing, err)
		}
		if out.Len() != 0 {
			t.Fatalf("%v: unexpected output %q", args, out.String())
		}
	}
	var out, stderr bytes.Buffer
	if err := execute(context.Background(), []string{"run", "--config", missing, "--help"}, &out, &stderr); err != nil || !strings.Contains(stderr.String(), "Usage of run:") {
		t.Fatalf("help should bypass missing configuration: %v, %q", err, stderr.String())
	}
	out.Reset()
	if err := execute(context.Background(), []string{"--help"}, &out, &stderr); err != nil || strings.TrimSpace(out.String()) != usage {
		t.Fatalf("expected usage without loading configuration: %v, %q", err, out.String())
	}

}
func TestCredentialAliasOfModelKey(t *testing.T) {
	d := t.TempDir()
	if e := os.WriteFile(filepath.Join(d, "instructions.md"), []byte("trusted"), 0600); e != nil {
		t.Fatal(e)
	}
	cfg := filepath.Join(d, "harness.yaml")
	yaml := `version: 1
agent: {model: test, api_key_env: TEST_MODEL_KEY, instructions: instructions.md}
environment: {image: incident:test, workspace: /workspace, shell: /bin/bash, network: none}
permissions: {mode: read-only}
limits: {timeout: 1m, max_iterations: 2, max_tokens: 100}
memory: {driver: sqlite, path: run.db}
output: {format: markdown, directory: reports}
credentials:
  mongodb: {env: {MONGODB_URI: TEST_MONGO_URI}}
`
	if e := os.WriteFile(cfg, []byte(yaml), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("TEST_MODEL_KEY", "test-model-secret")
	t.Setenv("TEST_MONGO_URI", "mongodb://user:test-model-secret@example.com/")
	e := execute(context.Background(), []string{"run", "--config", cfg, "--task", "test"}, &bytes.Buffer{}, &bytes.Buffer{})
	if e == nil || e.Error() != "model API key cannot be supplied to worker" {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(d, "run.db")); !os.IsNotExist(e) {
		t.Fatal("database created before alias rejection")
	}
}

// Even if provisioning and report export fail, the caller can recover the
// durable record using the same run ID that was printed before Docker started.
func TestRunIDBeforeProvisionAndOnExportFailure(t *testing.T) {
	d := t.TempDir()
	for _, file := range []struct {
		name, content string
		mode          os.FileMode
	}{
		{"instructions.md", "trusted", 0600},
		{"harness.yaml", `version: 1
agent: {model: test, api_key_env: TEST_RUN_KEY, instructions: instructions.md}
environment: {image: incident:test, workspace: /workspace, shell: /bin/bash, network: none}
permissions: {mode: read-only}
limits: {timeout: 1m, max_iterations: 2, max_tokens: 100}
memory: {driver: sqlite, path: run.db}
output: {format: markdown, directory: reports}
`, 0600},
		{"docker", `#!/bin/sh
cp "$TEST_RUN_OUTPUT" "$TEST_DOCKER_OBSERVED"
exit 1
`, 0700},
	} {
		if err := os.WriteFile(filepath.Join(d, file.name), []byte(file.content), file.mode); err != nil {
			t.Fatal(err)
		}
	}
	reports := filepath.Join(d, "reports")
	if err := os.Mkdir(reports, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(reports, 0755); err != nil {
		t.Fatal(err)
	}
	stdout, err := os.Create(filepath.Join(d, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	observedPath := filepath.Join(d, "docker-observed")
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_RUN_KEY", "synthetic-test-key")
	t.Setenv("TEST_RUN_OUTPUT", stdout.Name())
	t.Setenv("TEST_DOCKER_OBSERVED", observedPath)
	cfg := filepath.Join(d, "harness.yaml")
	err = execute(context.Background(), []string{"run", "--config", cfg, "--task", "test"}, stdout, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "report directory must be a private directory") {
		t.Fatalf("expected export failure, got %v", err)
	}
	observed, err := os.ReadFile(observedPath)
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.TrimSpace(string(observed))
	id, ok := strings.CutPrefix(prefix, "run_id=")
	if !ok || !application.ValidRunID(id) {
		t.Fatalf("missing run ID when Docker was invoked: %q", observed)
	}
	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	if want := "run_id=" + id + "\nrun_id=" + id + " status=incomplete\n"; string(output) != want {
		t.Fatalf("expected initial ID and final status, got %q", output)
	}
	// Recovery uses only the database configuration, even after an earlier
	// runtime prompt disappears and launch settings become unusable.
	if err := os.Remove(filepath.Join(d, "instructions.md")); err != nil {
		t.Fatal(err)
	}
	configBytes, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configBytes = bytes.ReplaceAll(configBytes, []byte("network: none"), []byte("network: host"))
	configBytes = bytes.ReplaceAll(configBytes, []byte("image: incident:test"), []byte("image: []"))
	if err := os.WriteFile(cfg, configBytes, 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(d, "run.db")
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	if err := execute(context.Background(), []string{"report", "--config", cfg, "--run-id", id}, &report, &bytes.Buffer{}); err != nil || !strings.Contains(report.String(), "Investigation incomplete") {
		t.Fatalf("could not recover report from SQLite: %v, %s", err, report.String())
	}
	var replay bytes.Buffer
	if err := execute(context.Background(), []string{"replay", "--config", cfg, "--run-id", id}, &replay, &bytes.Buffer{}); err != nil || !strings.Contains(replay.String(), id) {
		t.Fatalf("could not replay stored events: %v %s", err, replay.String())
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("recovery modified the stored database: %v", err)
	}
}
