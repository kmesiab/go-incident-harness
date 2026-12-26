//go:build docker_integration

// This tests the real Docker worker, not a model or incident investigation.
// No synthetic repository, model response, database, or diagnosis is used.
package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

const repositoryURL = "https://github.com/kmesiab/weird-earth"

func docker(t *testing.T, ctx context.Context, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func run(t *testing.T, ctx context.Context, w contract.Worker, shell string) contract.Result {
	t.Helper()
	res, err := w.Exec(ctx, contract.Command{Shell: shell, CWD: contract.WorkerWorkspace})
	if err == nil && res.Running {
		res = waitCommand(t, ctx, w, res)
	}
	if err != nil || res.ExitCode != 0 || res.Truncated {
		t.Fatalf("worker command failed: %v (exit=%d, truncated=%t)\nstdout:\n%s\nstderr:\n%s", err, res.ExitCode, res.Truncated, res.Stdout, res.Stderr)
	}
	return res
}

// The test waits just as an operator would: ordinary terminal commands read
// the process's exit status and output, while other commands can execute.
func waitCommand(t *testing.T, ctx context.Context, w contract.Worker, res contract.Result) contract.Result {
	t.Helper()
	if !res.Running || res.JobDirectory == "" || res.PID <= 1 || res.ExitCode != -1 {
		t.Fatalf("invalid running command result: %+v", res)
	}
	for {
		status, err := w.Exec(ctx, contract.Command{Shell: fmt.Sprintf("test -e %q/stdout.done && test -e %q/stderr.done && cat %q/status", res.JobDirectory, res.JobDirectory, res.JobDirectory)})
		if err != nil || status.Running || status.Truncated {
			t.Fatalf("status check: %+v %v", status, err)
		}
		if status.ExitCode == 0 {
			code, err := strconv.Atoi(strings.TrimSpace(status.Stdout))
			if err != nil {
				t.Fatal(err)
			}
			result, err := w.Exec(ctx, contract.Command{Shell: fmt.Sprintf("cat %q/stdout; cat %q/stderr >&2", res.JobDirectory, res.JobDirectory)})
			if err != nil || result.Running || result.ExitCode != 0 || result.Truncated {
				t.Fatalf("read command output: %+v %v", result, err)
			}
			result.ExitCode = code
			return result
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func verifyTerminalRecovery(t *testing.T, ctx context.Context, w contract.Worker) {
	t.Helper()
	res, err := w.Exec(ctx, contract.Command{Shell: `printf 'quick\n'; printf 'stderr\n' >&2; exit 9`})
	if err != nil || res.Running || res.ExitCode != 9 || res.Stdout != "quick\n" || res.Stderr != "stderr\n" {
		t.Fatalf("quick command output changed: %+v %v", res, err)
	}
	start := time.Now()
	res, err = w.Exec(ctx, contract.Command{Shell: `printf before; sleep 12; printf after; exit 4`})
	if err != nil || !res.Running || time.Since(start) >= 12*time.Second {
		t.Fatalf("long command blocked the operator: %+v %v", res, err)
	}
	other := run(t, ctx, w, fmt.Sprintf("test ! -e %q/stdout && test ! -e %q/status && printf available", res.JobDirectory, res.JobDirectory))
	if other.Stdout != "available" {
		t.Fatalf("terminal was blocked or incomplete output was published: %+v", other)
	}
	completed := waitCommand(t, ctx, w, res)
	if completed.ExitCode != 4 || completed.Stdout != "beforeafter" {
		t.Fatalf("command could not finish normally: %+v", completed)
	}
	collector, ok := w.(contract.JobCollector)
	if !ok {
		t.Fatal("worker does not support capture observation")
	}
	verifyObservedExecutionDuration(t, ctx, collector, res.JobDirectory, start)
	verifyTerminalSignals(t, ctx, w, collector)
}

// Wait after the command's status and streams are already available. The
// measured execution time must exclude this deliberate observation delay.
func verifyObservedExecutionDuration(t *testing.T, ctx context.Context, collector contract.JobCollector, dir string, start time.Time) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(4 * time.Second):
	}
	result, ready, err := collector.ObserveJob(ctx, dir)
	if err != nil || !ready || result.ExitCode != 4 || result.Stdout != "beforeafter" || result.Stderr != "" {
		t.Fatalf("completed 12-second job observation: %+v ready=%t err=%v", result, ready, err)
	}
	// Allow scheduler/clock granularity overhead without accepting the
	// foreground observation window or the later host collection time.
	if result.Duration < 11800*time.Millisecond || result.Duration > 15*time.Second ||
		time.Since(start)-result.Duration < 3*time.Second {
		t.Fatalf("incorrect execution duration: captured=%s elapsed=%s", result.Duration, time.Since(start))
	}
	if err := collector.ReleaseJob(ctx, dir); err != nil {
		t.Fatalf("release observed completed capture: %v", err)
	}
}

func verifyTerminalSignals(t *testing.T, ctx context.Context, w contract.Worker, collector contract.JobCollector) {
	t.Helper()
	for _, tc := range []struct {
		signal string
		exit   int
	}{
		{"TERM", 143}, {"INT", 130}, {"QUIT", 131},
	} {
		res, err := w.Exec(ctx, contract.Command{Shell: `printf started; exec sleep 120`})
		if err != nil || !res.Running || res.PID <= 1 || res.JobDirectory == "" {
			t.Fatalf("%s interrupt test not running: %+v %v", tc.signal, res, err)
		}
		pid := res.PID
		if res.ProcessGroup {
			pid = -pid
		}
		run(t, ctx, w, fmt.Sprintf("kill -%s %d", tc.signal, pid))

		// Fail quickly if the requested signal was ignored instead of
		// waiting for the independent 120-second job to finish normally.
		signalCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		for {
			completed, ready, err := collector.ObserveJob(signalCtx, res.JobDirectory)
			if err != nil {
				cancel()
				t.Fatalf("%s observation failed: %+v ready=%t err=%v", tc.signal, completed, ready, err)
			}
			if ready {
				if completed.ExitCode != tc.exit || completed.Stdout != "started" {
					cancel()
					t.Fatalf("%s did not interrupt command: %+v", tc.signal, completed)
				}
				if err := collector.ReleaseJob(signalCtx, res.JobDirectory); err != nil {
					cancel()
					t.Fatalf("release %s capture: %v", tc.signal, err)
				}
				cancel()
				break
			}
			select {
			case <-signalCtx.Done():
				cancel()
				t.Fatalf("%s did not terminate command within 10 seconds", tc.signal)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if run(t, ctx, w, "printf available").Stdout != "available" {
		t.Fatal("cannot use terminal after signal")
	}
}

func TestRealDockerWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Minute)
	defer cancel()
	image := os.Getenv("BROWSER_IMAGE")
	if image == "" {
		image = "incident-worker:browser"
	}
	docker(t, ctx, "info")
	// Confirm neither extra tool is baked into the selected standard image.
	docker(t, ctx, "run", "--rm", "--network", "none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--entrypoint", "/bin/sh", image, "-ec", "! command -v tree && ! command -v ed")
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	network := "incident-real-repo-" + hex.EncodeToString(id[:])
	// Native git must reach the actual public GitHub repo. There are no credentials
	// or private incident records in these disposable test workers.
	docker(t, ctx, "network", "create", network)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(t, clean, "network", "rm", network)
	})

	runID := network
	w, err := worker.New().Provision(ctx, contract.WorkerSpec{
		RunID: runID, Image: image, User: contract.WorkerUserRoot, Workspace: "/workspace", Shell: "/bin/bash", Network: network,
		Packages: []string{"tree"}, Tools: []string{"tree", "playwright", "playwright-mcp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Errorf("close worker: %v", err)
		}
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if remaining := docker(t, clean, "ps", "-aq", "--filter", "label=incident.harness.run="+runID); remaining != "" {
			t.Errorf("worker not removed: %s", remaining)
		}
	})
	inv, err := w.Inventory(ctx)
	if err != nil || len(inv.Revisions) != 0 ||
		inv.Tools["tree"] == contract.ToolUnavailable || inv.Tools["tree"] == "" ||
		inv.Tools["playwright"] == contract.ToolUnavailable || inv.Tools["playwright"] == "" ||
		inv.Tools["playwright-mcp"] == contract.ToolUnavailable || inv.Tools["playwright-mcp"] == "" {
		t.Fatalf("unexpected initial inventory: %+v, %v", inv, err)
	}
	result := run(t, ctx, w, `set -euo pipefail
test "$(pwd)" = /workspace
cd /tmp
test "$(pwd)" = /tmp
cd /workspace
test -z "$(find . -mindepth 1 -maxdepth 1 -print -quit)"
test "$(id -u)" = 0
grep -E '^NoNewPrivs:[[:space:]]+1$' /proc/self/status
test ! -S /var/run/docker.sock
command -v tree
command -v playwright
command -v playwright-mcp
playwright --version
playwright-mcp --help >/dev/null
npm --version
npx --version
if command -v ed; then exit 1; fi
git clone --depth 1 --no-recurse-submodules -- `+repositoryURL+` weird-earth
test "$(git -C weird-earth remote get-url origin)" = '`+repositoryURL+`'
printf 'REAL_REPO_REVISION=%s\n' "$(git -C weird-earth rev-parse HEAD)"
test -s weird-earth/internal/dashboard/static/index.html
test -z "$(git -C weird-earth status --porcelain)"
# The test, not the harness, starts the upstream CLI with a loopback-only
# listener. It owns both processes and keeps the one negotiated session.
state=/tmp/incident-mcp-test
mkdir -m 700 "$state"
executable=$(node -e 'console.log(require("playwright").chromium.executablePath())')
test -x "$executable"
python3 -m http.server 8787 --bind 127.0.0.1 --directory weird-earth/internal/dashboard/static </dev/null >"$state/dashboard.log" 2>&1 &
server_pid=$!
HOME="$state" playwright-mcp --host 127.0.0.1 --port 8931 --headless --browser chrome \
  --executable-path "$executable" --isolated --no-sandbox --ignore-roots --no-webmcp \
  --image-responses omit --output-dir "$state" </dev/null >"$state/mcp.log" 2>&1 &
mcp_pid=$!
trap 'kill "$mcp_pid" "$server_pid" 2>/dev/null || true' EXIT
printf '%s %s\n' "$server_pid" "$mcp_pid" >"$state/pids"
for attempt in {1..10}; do curl --noproxy '*' -fsS --max-time 1 http://127.0.0.1:8787/ >/dev/null && break; sleep 1; done
endpoint=http://127.0.0.1:8931/mcp
for attempt in {1..10}; do
  curl --noproxy '*' -sS --max-time 1 "$endpoint" >/dev/null && break
  kill -0 "$mcp_pid" || { cat "$state/mcp.log"; exit 1; }
  sleep 1
done
headers=(--noproxy '*' -fsS --max-time 45 -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'MCP-Protocol-Version: 2025-11-25')
curl "${headers[@]}" -D "$state/init.headers" \
  -d '{"jsonrpc":"2.0","id":101,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"integration","version":"1"}}}' "$endpoint" >"$state/init.body"
# Upstream can return JSON or a finite event stream. Strip only SSE framing.
sed -e '/^event:/d' -e '/^id:/d' -e '/^retry:/d' -e '/^:/d' -e 's/^data:[[:space:]]*//' "$state/init.body" |
  jq -e 'select(.id == 101 and .error == null) | .result.protocolVersion == "2025-11-25"' >/dev/null
session=$(awk 'tolower($1) == "mcp-session-id:" {sub(/\r$/, "", $2); print $2; exit}' "$state/init.headers")
test -n "$session"
printf '%s\n' "$session" >"$state/session"
headers+=(-H "Mcp-Session-Id: $session")
curl "${headers[@]}" -d '{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}' "$endpoint" >/dev/null
curl "${headers[@]}" -d '{"jsonrpc":"2.0","id":102,"method":"tools/list","params":{}}' "$endpoint" |
  sed -e '/^event:/d' -e '/^id:/d' -e '/^retry:/d' -e '/^:/d' -e 's/^data:[[:space:]]*//' |
  jq -e 'select(.id == 102 and .error == null) | (any(.result.tools[]; .name == "browser_navigate") and any(.result.tools[]; .name == "browser_snapshot"))' >/dev/null
echo 'MCP_TOOLS_LISTED'
curl "${headers[@]}" -d '{"jsonrpc":"2.0","id":103,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"http://127.0.0.1:8787/"}}}' "$endpoint" |
  sed -e '/^event:/d' -e '/^id:/d' -e '/^retry:/d' -e '/^:/d' -e 's/^data:[[:space:]]*//' |
  jq -e 'select(.id == 103 and .error == null) | .result | (.isError != true) and any(.content[]?; .type == "text" and (.text | contains("http://127.0.0.1:8787/")))' >/dev/null
echo 'MCP_DASHBOARD_NAVIGATED'
apt-get update
apt-get install -y ed
command -v ed
ed --version
echo 'NATIVE_APT_INSTALL_OK'
test -z "$(git -C weird-earth status --porcelain)"
# Leave both local processes alive for the independent next shell invocation.
trap - EXIT
`)
	for _, marker := range []string{"REAL_REPO_REVISION=", "MCP_TOOLS_LISTED", "MCP_DASHBOARD_NAVIGATED", "NATIVE_APT_INSTALL_OK"} {
		if !strings.Contains(result.Stdout, marker) {
			t.Fatalf("missing %s in output:\n%s", marker, result.Stdout)
		}
	}
	// A separate invocation sees the same checkout, package and browser session.
	// It must snapshot the current page without a new initialization/navigation.
	second := run(t, ctx, w, `set -euo pipefail
test "$(pwd)" = /workspace
test -d weird-earth/.git
command -v ed >/dev/null
printf 'REAL_REPO_REVISION=%s\n' "$(git -C weird-earth rev-parse HEAD)"
state=/tmp/incident-mcp-test
read -r server_pid mcp_pid <"$state/pids"
trap 'kill "$mcp_pid" "$server_pid" 2>/dev/null || true' EXIT
kill -0 "$server_pid"
kill -0 "$mcp_pid"
session=$(cat "$state/session")
test -n "$session"
curl --noproxy '*' -fsS --max-time 45 \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -H 'MCP-Protocol-Version: 2025-11-25' -H "Mcp-Session-Id: $session" \
  -d '{"jsonrpc":"2.0","id":104,"method":"tools/call","params":{"name":"browser_snapshot","arguments":{}}}' http://127.0.0.1:8931/mcp |
  sed -e '/^event:/d' -e '/^id:/d' -e '/^retry:/d' -e '/^:/d' -e 's/^data:[[:space:]]*//' |
  jq -e 'select(.id == 104 and .error == null) | .result | (.isError != true) and any(.content[]?; .type == "text" and (.text | contains("http://127.0.0.1:8787/"))) and any(.content[]?; .type == "text" and (.text | contains("weird-earth")))' >/dev/null
echo 'CHECKED_OUT_DASHBOARD_VISIBLE'
echo 'WORKER_STATE_PRESERVED'
`)
	lines := strings.Split(strings.TrimSpace(second.Stdout), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "REAL_REPO_REVISION=") ||
		!strings.Contains(result.Stdout, lines[0]) || lines[1] != "CHECKED_OUT_DASHBOARD_VISIBLE" ||
		lines[2] != "WORKER_STATE_PRESERVED" {
		t.Fatalf("worker or browser session state not preserved across independent commands: %s", second.Stdout)
	}
	// Exercise the other product path: a YAML-configured repository is present
	// before the first model command, at the exact requested revision.
	revision := strings.TrimPrefix(lines[0], "REAL_REPO_REVISION=")
	baseImage := os.Getenv("BASE_IMAGE")
	if baseImage == "" {
		baseImage = "incident-worker:local"
	}
	dir := t.TempDir()
	instructions := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(instructions, []byte("Investigate the assignment."), 0600); err != nil {
		t.Fatal(err)
	}
	yaml := fmt.Sprintf(`version: 1
agent: {model: unused, instructions: AGENTS.md}
environment:
  image: %q
  user: root
  workspace: /workspace
  shell: /bin/bash
  network: %q
repositories:
  - name: configured-app
    url: %q
    revision: %q
permissions: {mode: read-only}
limits: {timeout: 10m, max_iterations: 30}
memory: {driver: sqlite, path: data/run.db}
output: {format: markdown, directory: reports}
`, baseImage, network, repositoryURL, revision)
	configPath := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(configPath, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	spec := cfg.WorkerSpec()
	spec.RunID = runID + "-configured"
	configured, err := worker.New().Provision(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := configured.Close(); err != nil {
			t.Errorf("close configured worker: %v", err)
		}
	})
	configuredInventory, err := configured.Inventory(ctx)
	if err != nil || configuredInventory.Revisions["configured-app"] != revision {
		t.Fatalf("configured checkout missing or wrong revision: %+v %v", configuredInventory, err)
	}
	provisioned := run(t, ctx, configured, `set -eu
test -d /workspace/configured-app/.git
test -s /workspace/configured-app/internal/dashboard/static/index.html
git -C /workspace/configured-app rev-parse HEAD
`)
	if strings.TrimSpace(provisioned.Stdout) != revision {
		t.Fatalf("configured checkout does not match requested revision: %s", provisioned.Stdout)
	}
	t.Logf("Real Docker worker checks passed:\n%s", result.Stdout)
}

// Provision two real, unmodified distro base images that do not ship Git.
// Git must exist before inference without tools, packages or repositories in
// the configuration; exercise the native installed Git over HTTPS as well.
func TestMandatoryGitBaseline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	network := "incident-git-baseline-" + hex.EncodeToString(id[:])
	docker(t, ctx, "network", "create", network)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(t, clean, "network", "rm", network)
	})
	for _, tc := range []struct{ name, image, shell, user string }{
		{"debian", "debian:bookworm-slim", "/bin/bash", contract.WorkerUserIncident},
		{"alpine", "alpine:3.22", "/bin/sh", contract.WorkerUserRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docker(t, ctx, "pull", tc.image)
			docker(t, ctx, "run", "--rm", "--network", "none", "--entrypoint", "/bin/sh", tc.image, "-ec", "! command -v git")
			w, err := worker.New().Provision(ctx, contract.WorkerSpec{
				RunID: network + "-" + tc.name, Image: tc.image, Shell: tc.shell, User: tc.user, Network: network,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := w.Close(); err != nil {
					t.Error(err)
				}
			})
			inv, err := w.Inventory(ctx)
			if err != nil || len(inv.Revisions) != 0 || !strings.Contains(inv.Environment, "mandatory Git baseline") {
				t.Fatalf("invalid baseline inventory: %+v %v", inv, err)
			}
			// Exercise /bin/bash and /bin/sh, including the distro's native
			// process management utilities (no additional packages).
			verifyTerminalRecovery(t, ctx, w)
			result := run(t, ctx, w, `set -eu
test "$(pwd)" = /workspace
test ! -e weird-earth
git --version
git clone --depth 1 --no-recurse-submodules -- `+repositoryURL+` weird-earth
test -s weird-earth/internal/dashboard/static/index.html
test -z "$(git -C weird-earth status --porcelain)"
git -C weird-earth rev-parse HEAD
`)
			t.Logf("%s Git baseline available without YAML packages:\n%s", tc.name, result.Stdout)
			// A direct Worker caller owns cleanup. Keep a completed capture
			// unacknowledged to prove a canceled subsequent exec cannot erase it.
			completed, err := w.Exec(ctx, contract.Command{Shell: "printf prior-output; printf prior-error >&2; exit 7"})
			if err != nil || completed.Running || completed.ExitCode != 7 || completed.CompletedCapture == "" ||
				completed.Stdout != "prior-output" || completed.Stderr != "prior-error" {
				t.Fatalf("prior completed capture unavailable: %+v %v", completed, err)
			}
			collector, ok := w.(contract.JobCollector)
			if !ok {
				t.Fatal("worker does not support capture observation")
			}
			label := "label=incident.harness.run=" + network + "-" + tc.name
			workerID := docker(t, ctx, "ps", "-aq", "--filter", label)
			if workerID == "" || strings.Contains(workerID, "\n") {
				t.Fatalf("expected exactly one provisioned worker, got %q", workerID)
			}

			// Cancel while the later exec is actually active. The command
			// publishes a marker before sleeping; the test checks that marker
			// inside the real worker, rather than relying on a timed guess.
			cancelCtx, cancelRun := context.WithCancel(ctx)
			defer cancelRun()
			pending, err := w.Exec(cancelCtx, contract.Command{Shell: "exec sleep 120"})
			if err != nil || !pending.Running {
				t.Fatalf("detached cancellation command did not start: %+v %v", pending, err)
			}
			type execOutcome struct {
				result contract.Result
				err    error
			}
			done := make(chan execOutcome, 1)
			go func() {
				res, err := w.Exec(cancelCtx, contract.Command{Shell: "printf started > /workspace/.cancel-test-started; exec sleep 120"})
				done <- execOutcome{res, err}
			}()
			markerCtx, stopMarker := context.WithTimeout(ctx, 4*time.Second)
			for {
				probe := exec.CommandContext(markerCtx, "docker", "exec", workerID, tc.shell, "-c", "test -f /workspace/.cancel-test-started")
				if probe.Run() == nil {
					break
				}
				select {
				case early := <-done:
					stopMarker()
					t.Fatalf("later exec returned before cancellation: %+v %v", early.result, early.err)
				case <-markerCtx.Done():
					stopMarker()
					t.Fatal("later exec did not publish its start marker")
				case <-time.After(25 * time.Millisecond):
				}
			}
			stopMarker()
			cancelRun()
			select {
			case canceled := <-done:
				if !errors.Is(canceled.err, context.Canceled) {
					t.Fatalf("active exec did not return cancellation: %+v %v", canceled.result, canceled.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("active exec did not return after cancellation")
			}
			if _, err := w.Exec(cancelCtx, contract.Command{Shell: "true"}); !errors.Is(err, context.Canceled) {
				t.Fatalf("already canceled exec did not reject cancellation: %v", err)
			}
			if remaining := docker(t, ctx, "ps", "-aq", "--filter", label); remaining != workerID {
				t.Fatalf("worker was removed before owner cleanup: expected %q, got %q", workerID, remaining)
			}
			auditCtx, stopAudit := context.WithTimeout(ctx, 30*time.Second)
			defer stopAudit()
			observed, ready, err := collector.ObserveJob(auditCtx, completed.CompletedCapture)
			if err != nil || !ready || observed.ExitCode != 7 || observed.Stdout != "prior-output" || observed.Stderr != "prior-error" {
				t.Fatalf("canceling a later exec erased prior evidence: %+v ready=%t err=%v", observed, ready, err)
			}
			if err := collector.ReleaseJob(auditCtx, completed.CompletedCapture); err != nil {
				t.Fatalf("release observed prior capture: %v", err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("owner cleanup after cancellation: %v", err)
			}
			if remaining := docker(t, auditCtx, "ps", "-aq", "--filter", label); remaining != "" {
				t.Fatalf("worker still exists after owner cleanup: %s", remaining)
			}
		})
	}
}
