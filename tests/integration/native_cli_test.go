//go:build docker_integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Explicit protocol regression, not an LLM benchmark. Exercise the built CLI,
// actual Docker shell and SQLite audit against a local scripted HTTP provider.
func TestCLINativeBatchAndRunningCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	image := os.Getenv("BASE_IMAGE")
	if image == "" {
		image = "incident-worker:local"
	}
	var turns atomic.Int32
	respond := func(w http.ResponseWriter, ids, commands []string) {
		calls := make([]map[string]any, len(ids))
		for i, id := range ids {
			args, _ := json.Marshal(map[string]string{"shell": commands[i]})
			calls[i] = map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "command", "arguments": string(args)}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"tool_calls": calls}}}, "usage": map[string]int{"total_tokens": 10}})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Parallel bool `json:"parallel_tool_calls"`
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
				ToolCalls  []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Parallel {
			t.Error("invalid native HTTP request")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		fail := func(reason string) {
			t.Error(reason)
			http.Error(w, reason, http.StatusBadRequest)
		}
		switch turns.Add(1) {
		case 1:
			respond(w, []string{"write", "read", "wait"}, []string{"printf batch-ok > /workspace/batch-state", "cat /workspace/batch-state", "printf ready; sleep 90"})
		case 2:
			if len(body.Messages) != 6 || body.Messages[2].Role != "assistant" || len(body.Messages[2].ToolCalls) != 3 {
				fail("first assistant batch was not replayed intact")
				return
			}
			for i, id := range []string{"write", "read", "wait"} {
				if body.Messages[2].ToolCalls[i].ID != id || body.Messages[3+i].ToolCallID != id || body.Messages[3+i].Role != "tool" {
					fail("assistant batch tool result correlation failed")
					return
				}
			}
			var read, running contract.Result
			if json.Unmarshal([]byte(body.Messages[4].Content), &read) != nil || read.ExitCode != 0 || read.Stdout != "batch-ok" || json.Unmarshal([]byte(body.Messages[5].Content), &running) != nil || !running.Running || running.ExitCode != -1 || running.PID <= 0 || !strings.HasPrefix(running.JobDirectory, "/tmp/.incident-command-") || strings.ContainsAny(running.JobDirectory, "'\n\r") {
				fail("worker result for batch or long command is invalid")
				return
			}
			pid := running.PID
			if running.ProcessGroup {
				pid = -pid
			}
			inspect := fmt.Sprintf(`test ! -e '%s/stdout' && kill -TERM -- %d && i=0 && while [ "$i" -lt 30 ]; do if test -e '%s/status' && test -e '%s/stdout.done' && test -e '%s/stderr.done'; then exit 0; fi; sleep 0.1; i=$((i + 1)); done; exit 1`, running.JobDirectory, pid, running.JobDirectory, running.JobDirectory, running.JobDirectory)
			respond(w, []string{"interrupt", "new-command"}, []string{inspect, "printf responsive"})
		case 3:
			if len(body.Messages) != 11 || len(body.Messages[6].ToolCalls) != 2 || body.Messages[7].ToolCallID != "interrupt" || body.Messages[8].ToolCallID != "new-command" {
				fail("second batch was not replayed intact")
				return
			}
			var killed, responsive contract.Result
			if json.Unmarshal([]byte(body.Messages[7].Content), &killed) != nil || killed.ExitCode != 0 || killed.Stdout != "" || json.Unmarshal([]byte(body.Messages[8].Content), &responsive) != nil || responsive.ExitCode != 0 || responsive.Stdout != "responsive" {
				fail("could not inspect, interrupt, or execute a new command")
				return
			}
			var running contract.Result
			var collected, released struct {
				JobEvent contract.Event `json:"job_event"`
			}
			if json.Unmarshal([]byte(body.Messages[5].Content), &running) != nil ||
				body.Messages[9].Role != "user" || json.Unmarshal([]byte(body.Messages[9].Content), &collected) != nil ||
				collected.JobEvent.Kind != contract.EventJobResult || collected.JobEvent.Batch != 1 || collected.JobEvent.ToolCallID != "wait" ||
				collected.JobEvent.Result == nil || collected.JobEvent.Result.ExitCode != 143 || collected.JobEvent.Result.Stdout != "ready" ||
				collected.JobEvent.Result.JobDirectory != running.JobDirectory || body.Messages[10].Role != "user" ||
				json.Unmarshal([]byte(body.Messages[10].Content), &released) != nil || released.JobEvent.Kind != contract.EventJobReleased ||
				released.JobEvent.ToolCallID != "wait" || !strings.Contains(released.JobEvent.Message, running.JobDirectory) {
				fail("missing or wrong completed job observations")
				return
			}
			respond(w, []string{"verify-removed"}, []string{fmt.Sprintf("test ! -e '%s'", running.JobDirectory)})
		case 4:
			var verified contract.Result
			if len(body.Messages) != 13 || len(body.Messages[11].ToolCalls) != 1 || body.Messages[12].ToolCallID != "verify-removed" ||
				json.Unmarshal([]byte(body.Messages[12].Content), &verified) != nil || verified.ExitCode != 0 {
				fail("completed capture still present or tool history changed")
				return
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"Native batch and terminal progress verified."}}],"usage":{"total_tokens":5}}`)
		default:
			fail("unexpected additional model request")
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Use the terminal."), 0600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`version: 1
sentinel: auto
agent:
  model: local-protocol-test
  instructions: AGENTS.md
  endpoint: %q
  allow_loopback_http: true
  api_key_env: INCIDENT_TEST_API_KEY
environment:
  image: %q
  user: root
  workspace: /workspace
  shell: /bin/bash
  network: none
permissions: {mode: read-only}
limits: {timeout: 1m, max_iterations: 8}
memory: {driver: sqlite, path: data/run.db}
output: {format: markdown, directory: reports}
`, server.URL+"/v1", image)
	configPath := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := filepath.Abs("../../bin/incident")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("INCIDENT_TEST_API_KEY", "local-regression-only")
	cmd := exec.CommandContext(ctx, binary, "run", "--config", configPath, "--task", "Exercise the shell.")
	output, err := cmd.CombinedOutput()
	if err != nil || turns.Load() != 4 || !strings.Contains(string(output), "status=complete") {
		t.Fatalf("CLI run failed: %v, requests=%d, output=%s", err, turns.Load(), output)
	}
	var runID string
	for _, field := range strings.Fields(string(output)) {
		if strings.HasPrefix(field, "run_id=") {
			runID = strings.TrimPrefix(field, "run_id=")
		}
	}
	if runID == "" {
		t.Fatal("missing run ID")
	}
	replay, err := exec.CommandContext(ctx, binary, "replay", "--config", configPath, "--run-id", runID).Output()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	commands, results, collected, released := 0, 0, 0, 0
	durable := map[string]bool{}
	reclaimed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(replay)), "\n") {
		var e contract.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind == contract.EventCommand {
			commands++
		}
		if e.Kind == contract.EventResult {
			results++
			if e.Result != nil && !e.Result.Running && e.Result.JobDirectory == "" {
				durable[e.ToolCallID] = true
			}
		}
		if e.Kind == contract.EventJobResult {
			if e.ToolCallID != "wait" || e.Result == nil || e.Result.ExitCode != 143 || e.Result.Stdout != "ready" || e.Result.EvidenceID == "" || e.Result.Running {
				t.Fatalf("missing final observation of interrupted job: %+v", e)
			}
			collected++
			durable[e.ToolCallID] = true
		}
		if e.Kind == contract.EventJobReleased {
			if !durable[e.ToolCallID] || reclaimed[e.ToolCallID] {
				t.Fatalf("capture release without preceding durable result or duplicate release: %+v", e)
			}
			reclaimed[e.ToolCallID] = true
			released++
		}
		if e.Kind == contract.EventProtocolRejected {
			t.Fatalf("valid batch rejected: %s", e.Message)
		}
	}
	if commands != 6 || results != 6 || collected != 1 || released != 6 {
		t.Fatalf("audit expected six commands, six results, one job observation and six releases; got %d, %d, %d, %d", commands, results, collected, released)
	}
}
