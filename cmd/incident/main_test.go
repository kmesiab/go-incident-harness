package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestRecoverAfterProvisionFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir) // Force Docker lookup to fail before contacting any service.
	t.Setenv("OPENROUTER_API_KEY", "fixture-secret")
	path := filepath.Join(dir, "harness.yaml")
	cfg, err := os.ReadFile("../../harness.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := filepath.Abs("../../prompts/incident.md")
	if err != nil {
		t.Fatal(err)
	}
	cfg = bytes.ReplaceAll(cfg, []byte("./prompts/incident.md"), []byte(prompt))
	cfg = bytes.ReplaceAll(cfg, []byte("./data/runs.db"), []byte("./data/test.db"))
	if err = os.WriteFile(path, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = execute(t.Context(), []string{"run", "--config", path, "--task", "inspect fixture-secret"}, &out, io.Discard)
	start, _, _ := strings.Cut(out.String(), "\n")
	id, ok := strings.CutPrefix(start, "run_id=")
	if err == nil || !ok || id == "" || out.String() != start+"\n"+start+" status=incomplete\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	export := filepath.Join(dir, "reports", id+".md")
	report, err := os.ReadFile(export)
	if err != nil || !bytes.Contains(report, []byte("Investigation incomplete: cannot resolve approved worker image ID")) {
		t.Fatalf("%s %v", report, err)
	}
	if err = os.Remove(export); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(dir, "data", "test.db"), filepath.Join(dir, "saved.db")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "")
	const recovery = "version: 1\nstorage: {driver: sqlite, path: ./saved.db}\n"
	if err = os.WriteFile(path, []byte(recovery), 0600); err != nil {
		t.Fatal(err)
	}
	recoverRun := func(cmd string) string {
		out.Reset()
		if err := execute(t.Context(), []string{cmd, "--config", path, "--run-id", id}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := recoverRun("report"); got != string(report)+"\nCost: $0\n" {
		t.Fatal(got)
	}
	var event contract.Event
	replay := recoverRun("replay")
	if json.Unmarshal([]byte(replay), &event) != nil || event.RunID != id || event.Kind != contract.EventStarted ||
		event.Metadata == nil || event.Metadata.ConfiguredImage != "incident-worker:local" ||
		event.Task != "inspect [REDACTED]" || strings.Contains(replay, "fixture-secret") {
		t.Fatal(replay)
	}
}
