//go:build docker_integration

package integration

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

// Script only the provider. The binary, image build, Git checkout, browser,
// asynchronous shell, SQLite replay and cleanup are real.
func TestWorkstation(t *testing.T) {
	run := func(name string, args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	network := fmt.Sprintf("incident-ci-%d", os.Getpid())
	run("docker", "network", "create", network)
	defer run("docker", "network", "rm", network)
	var turn atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(b) || strings.Contains(string(b), "test-private-value") || r.Header.Get("Authorization") != "Bearer host-only-key" {
			t.Error("invalid or unsanitized provider input")
			http.Error(w, "request", 400)
			return
		}
		switch turn.Add(1) {
		case 1:
			var calls []any
			for i, cmd := range []string{"revision=" + revision + "\n" + browser, "printf independent; exit 7"} {
				args, _ := json.Marshal(map[string]string{"shell": cmd})
				calls = append(calls, map[string]any{"type": "function", "id": fmt.Sprint(i), "function": map[string]string{"name": "command", "arguments": string(args)}})
			}
			payload, _ := json.Marshal(calls)
			fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":%s}}],"usage":{"total_tokens":5,"cost":0.1}}`, payload)
		default:
			if !strings.Contains(string(b), `job_result`) {
				fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"wait","function":{"name":"command","arguments":"{\"shell\":\"sleep 2\"}"}}]}}],"usage":{"total_tokens":1,"cost":0.2}}`)
				return
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"verified"}}],"usage":{"total_tokens":2,"cost":0}}`)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	cfg := dir + "/run.yaml"
	prompt, err := os.ReadFile("../../prompts/incident.md")
	if err != nil || os.WriteFile(dir+"/prompt", prompt, 0600) != nil {
		t.Fatal("runtime instructions unavailable")
	}
	data := fmt.Sprintf(workstation, server.URL, os.Getenv("BROWSER_IMAGE"), network, revision)
	if err := os.WriteFile(cfg, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_MODEL_KEY", "host-only-key")
	t.Setenv("TEST_PW", "test-private-value")
	cli := func(op, flag, value string) string {
		return run("../../bin/incident", op, "--config", cfg, flag, value)
	}
	out := cli("run", "--task", "exercise workstation")
	id := strings.TrimPrefix(strings.Fields(out)[0], "run_id=")
	report := cli("report", "--run-id", id)
	if !strings.Contains(out, "status=complete") || !strings.HasPrefix(report, "verified\nCost: $") {
		t.Fatal(out, report)
	}
	replay := cli("replay", "--run-id", id)
	for _, want := range []string{`"running":true`, `"exit_code":7`, `"stdout":"independent"`, `browser-ok\n"`, `"kind":"job_result"`, `"kind":"job_released"`, "[REDACTED]", `"cost":0.1`} {
		if !strings.Contains(replay, want) {
			t.Errorf("missing %s in replay", want)
		}
	}
	if strings.Contains(replay, "test-private-value") || run("docker", "ps", "-aq", "--filter", "label=incident.harness.run="+id) != "" {
		t.Fatal("credential or container leaked")
	}
}

const revision = "b3b45cc34077fb0e93f64ac7561fccc4d0ab9918a5be2e89798dd6e6ac645b40"

//go:embed workstation.yaml.tmpl
var workstation string

//go:embed browser.sh
var browser string

func TestImageWorkspace(t *testing.T) {
	build := exec.CommandContext(t.Context(), "docker", "build", "--quiet", "-")
	build.Stdin = strings.NewReader("FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c\nWORKDIR /app/site\n")
	id, err := build.Output()
	if err != nil {
		t.Fatal(err)
	}
	w, err := new(worker.Docker).Provision(t.Context(), c.WorkerSpec{WorkerSettings: c.WorkerSettings{Image: strings.TrimSpace(string(id)), Shell: "/bin/sh"}})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	res, err := w.Exec(t.Context(), c.Command{Shell: "pwd; ! command -v git"})
	if err != nil || res.Stdout != "/app/site\n" || res.ExitCode != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}
