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
	if err = os.WriteFile(path, bytes.ReplaceAll(cfg, []byte("./prompts/incident.md"), []byte(prompt)), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = execute(t.Context(), []string{"run", "--config", path, "--task", "inspect fixture-secret"}, &out, io.Discard)
	start, _, _ := strings.Cut(out.String(), "\n")
	id, ok := strings.CutPrefix(start, "run_id=")
	if err == nil || !ok || id == "" || out.String() != start+"\n"+start+" status=incomplete\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	report, err := os.ReadFile(filepath.Join(dir, "reports", id+".md"))
	if err != nil || !bytes.Contains(report, []byte("Investigation incomplete: cannot resolve approved worker image ID")) {
		t.Fatalf("%s %v", report, err)
	}
	t.Setenv("OPENROUTER_API_KEY", "")
	legacy := "version: 1\nmemory: {driver: sqlite, path: ./data/runs.db}\n"
	if err = os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	recoverRun := func(cmd string) string {
		out.Reset()
		if err := execute(t.Context(), []string{cmd, "--config", path, "--run-id", id}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := recoverRun("report"); got != string(report)+"\n" {
		t.Fatal(got)
	}
	var event contract.Event
	replay := recoverRun("replay")
	if json.Unmarshal([]byte(replay), &event) != nil || event.RunID != id || event.Kind != contract.EventStarted ||
		event.Metadata == nil || event.Metadata.ConfiguredImage != "incident-worker:local" ||
		event.Task != "inspect [REDACTED]" || strings.Contains(replay, "fixture-secret") {
		t.Fatal(replay)
	}
	if err = os.WriteFile(path, []byte(legacy+"storage: {driver: sqlite, path: ./data/runs.db}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = execute(t.Context(), []string{"report", "--config", path, "--run-id", id}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted both storage and memory")
	}
}
