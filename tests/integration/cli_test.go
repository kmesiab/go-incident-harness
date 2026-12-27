//go:build docker_integration

package integration

import (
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
			for i, cmd := range []string{browser, "printf independent; exit 7"} {
				args, _ := json.Marshal(map[string]string{"shell": cmd})
				calls = append(calls, map[string]any{"type": "function", "id": fmt.Sprint(i), "function": map[string]string{"name": "command", "arguments": string(args)}})
			}
			payload, _ := json.Marshal(calls)
			fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":%s}}],"usage":{"total_tokens":5}}`, payload)
		default:
			if !strings.Contains(string(b), `job_result`) {
				fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"wait","function":{"name":"command","arguments":"{\"shell\":\"sleep 2\"}"}}]}}],"usage":{"total_tokens":1}}`)
				return
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"verified"}}],"usage":{"total_tokens":2}}`)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	cfg := dir + "/run.yaml"
	prompt, err := os.ReadFile("../../prompts/incident.md")
	if err != nil || os.WriteFile(dir+"/prompt", prompt, 0600) != nil {
		t.Fatal("runtime instructions unavailable")
	}
	data := fmt.Sprintf(`version: 1
agent: {model: test, instructions: prompt, endpoint: %s/chat, api_key_env: TEST_MODEL_KEY, allow_loopback_http: true}
environment: {image: %s, user: root, network: %s, workspace: /workspace, shell: /bin/bash, packages: [tree]}
repositories: [{name: app, url: https://github.com/kmesiab/weird-earth, revision: %s}]
credentials: {postgres: {env: {PGPASSWORD: TEST_PW}}}
permissions: {mode: read-only}
limits: {timeout: 10m, max_iterations: 30, max_tokens: 50}
storage: {driver: sqlite, path: db}
output: {format: markdown, directory: reports}
`, server.URL, os.Getenv("BROWSER_IMAGE"), network, revision)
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
	if !strings.Contains(out, "status=complete") || cli("report", "--run-id", id) != "verified" {
		t.Fatal(out)
	}
	replay := cli("replay", "--run-id", id)
	for _, want := range []string{`"running":true`, `"exit_code":7`, `"stdout":"independent"`, `browser-ok\n"`, `"kind":"job_result"`, `"kind":"job_released"`, "[REDACTED]"} {
		if !strings.Contains(replay, want) {
			t.Errorf("missing %s in replay", want)
		}
	}
	if strings.Contains(replay, "test-private-value") || run("docker", "ps", "-aq", "--filter", "label=incident.harness.run="+id) != "" {
		t.Fatal("credential or container leaked")
	}
}

const revision = "b3b45cc34077fb0e93f64ac7561fccc4d0ab9918a5be2e89798dd6e6ac645b40"
const browser = `set -euo pipefail
test ! -S /var/run/docker.sock
test -z "${TEST_MODEL_KEY:-}"
test -n "$PGPASSWORD"
printf '%s\n' "$PGPASSWORD"
command -v tree
test "$(git -C app rev-parse HEAD)" = "` + revision + `"
test -s app/internal/dashboard/static/index.html
sleep 6
python3 -m http.server 8787 --bind 127.0.0.1 --directory app/internal/dashboard/static >/tmp/server.log 2>&1 &
server=$!
trap 'kill "$server"' EXIT
playwright-mcp --help >/dev/null
playwright screenshot --browser chromium http://127.0.0.1:8787 /tmp/app.png
test -s /tmp/app.png
echo browser-ok
exit 0`
