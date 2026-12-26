package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestValidateWorkerSpec(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*contract.WorkerSpec)
	}{
		{"host network", func(s *contract.WorkerSpec) { s.Network = "host" }},
		{"container network", func(s *contract.WorkerSpec) { s.Network = "container:target" }},
		{"option image", func(s *contract.WorkerSpec) { s.Image = "--privileged" }},
		{"workspace escape", func(s *contract.WorkerSpec) { s.Workspace = "/etc" }},
		{"host shell", func(s *contract.WorkerSpec) { s.Shell = "/usr/bin/docker" }},
		{"invalid env", func(s *contract.WorkerSpec) { s.Env = map[string]string{"a=b": "c"} }},
		{"reserved environment", func(s *contract.WorkerSpec) { s.Env = map[string]string{"BASH_ENV": "/tmp/evil"} }},
		{"repository escape", func(s *contract.WorkerSpec) {
			s.Repositories = []contract.Repository{{Name: "../evil", URL: "https://example.com/fixture"}}
		}},
		{"remote helper", func(s *contract.WorkerSpec) {
			s.Repositories = []contract.Repository{{Name: "test", URL: "ext::echo evil"}}
		}},
		{"tool injection", func(s *contract.WorkerSpec) { s.Tools = []string{"git; id"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := contract.WorkerSpec{Image: "incident-worker:local"}
			tc.mutate(&s)
			if contract.ValidateWorkerSpec(s) == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
	if err := contract.ValidateWorkerSpec(contract.WorkerSpec{Image: "incident-worker:local", Network: "diagnostics", Repositories: []contract.Repository{{Name: "app", URL: "file:///fixtures/app"}}, Tools: []string{"git", "aws"}}); err != nil {
		t.Fatal(err)
	}
}
func TestBoundedOutput(t *testing.T) {
	b := &bounded{max: 5}
	if n, err := b.Write([]byte("abcd")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := b.Write([]byte("efgh")); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if !b.truncated || string(b.data) != "abcde" {
		t.Fatalf("bad result: %+v", b)
	}
}

// The recording shim writes argument counts and NUL-delimited argv; spaces
// and newlines in command text cannot hide argument-boundary regressions.
func recordedArgs(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tokens := strings.Split(string(data), "\x00")
	if tokens[len(tokens)-1] != "" {
		t.Fatal("incomplete recording")
	}
	tokens = tokens[:len(tokens)-1]
	var calls [][]string
	for len(tokens) > 0 {
		n, err := strconv.Atoi(tokens[0])
		if err != nil || n < 1 || n >= len(tokens) {
			t.Fatal("invalid argv recording")
		}
		calls = append(calls, tokens[1:n+1])
		tokens = tokens[n+1:]
	}
	return calls
}
func hasArgs(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}
func findCall(t *testing.T, calls [][]string, match func([]string) bool) []string {
	t.Helper()
	for _, call := range calls {
		if match(call) {
			return call
		}
	}
	t.Fatal("expected Docker invocation missing")
	return nil
}
func assertCleanup(t *testing.T, calls [][]string, name string) {
	t.Helper()
	n := 0
	for _, a := range calls {
		if a[0] == "rm" {
			n++
			if !slices.Equal(a, []string{"rm", "--force", "--volumes", name}) {
				t.Fatalf("wrong cleanup target: %q", a)
			}
		}
	}
	if n != 1 {
		t.Fatalf("expected exactly one cleanup, got %d", n)
	}
}
func TestDockerInvocationAndClose(t *testing.T) {
	// A recording executable tests argument construction, not container isolation.
	// Real Docker security and lifecycle tests are the integration suite's role.
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac ;;
 exec) if [ "$2" = --detach ]; then
  case "${12}" in *ordinary-error*) printf 1 > "$DOCKER_TEST_LOG.error";; *) rm -f "$DOCKER_TEST_LOG.error";; esac
  exit 0
 fi
 case "$8" in
  incident-launch) if [ -f "$DOCKER_TEST_LOG.error" ]; then printf 'done 7 0\n'; else printf 'done 0 0\n'; fi ;;
  incident-output) if [ -f "$DOCKER_TEST_LOG.error" ]; then printf oops >&2; else printf 123456789; fi ;;
 esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	c, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local", MaxOutputBytes: 5, Env: map[string]string{"FIXTURE": "value"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Exec(context.Background(), contract.Command{CWD: "/workspace/../etc", Shell: "id"}); err != nil {
		t.Fatal("legacy CWD field must not interfere with commands", err)
	}
	res, err := c.Exec(context.Background(), contract.Command{CWD: "/workspace", Shell: "echo fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Stdout != "12345" {
		t.Fatalf("unexpected output %+v", res)
	}
	res, err = c.Exec(context.Background(), contract.Command{CWD: "/etc", Shell: "cd /etc && ordinary-error"})
	if err != nil || res.ExitCode != 7 || res.Stderr != "oops" {
		t.Fatalf("ordinary command error: %+v %v", res, err)
	}
	if _, err := c.Exec(context.Background(), contract.Command{CWD: "/tmp", Shell: "cd /tmp && ls"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(context.Background(), contract.Command{CWD: "/", Shell: "cd / && pwd"}); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	calls := recordedArgs(t, log)
	name := c.(*container).name
	run := findCall(t, calls, func(a []string) bool { return a[0] == "run" && slices.Contains(a, "--detach") })
	for _, pair := range [][]string{{"--name", name}, {"--network", "none"}, {"--user", "10001:10001"}, {"--workdir", "/workspace"}} {
		if !hasArgs(run, pair...) {
			t.Fatalf("missing exact args %q: %q", pair, run)
		}
	}
	for _, arg := range []string{"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pull=never", "--env-file"} {
		if !slices.Contains(run, arg) {
			t.Fatalf("missing arg %q", arg)
		}
	}
	if !slices.ContainsFunc(run, func(arg string) bool { return strings.HasPrefix(arg, "/workspace:rw,nosuid,nodev,exec,") }) {
		t.Fatal("workspace tmpfs missing")
	}
	if !hasArgs(run, "--tmpfs", "/tmp:rw,nosuid,nodev,exec,size=128m,mode=1777") {
		t.Fatal("executable nonroot temporary directory missing")
	}
	id := "sha256:" + strings.Repeat("a", 64)
	if !slices.Equal(run[len(run)-3:], []string{id, "-c", "exec sleep 86400000"}) || !slices.Contains(run, "--entrypoint=/bin/bash") {
		t.Fatalf("mutable image: %q", run)
	}
	findCall(t, calls, func(a []string) bool {
		return slices.Equal(a, []string{"image", "inspect", "--format", "{{json .Config.Volumes}}", id})
	})
	findCall(t, calls, func(a []string) bool { return a[0] == "run" && hasArgs(a, id, "-c") })
	var shells []string
	for _, a := range calls {
		for _, arg := range a {
			if slices.Contains([]string{"--privileged", "--volume", "--mount", "--pids-limit", "--ulimit", "FIXTURE=value", "docker.sock"}, arg) || strings.HasPrefix(arg, "--memory=") || strings.HasPrefix(arg, "--memory-swap=") || strings.HasPrefix(arg, "--cpus=") {
				t.Errorf("unsafe arg %q", arg)
			}
		}
		if a[0] == "exec" {
			if len(a) > 11 && a[1] == "--detach" && a[8] == "incident-supervise" {
				if !slices.Equal(a[:5], []string{"exec", "--detach", "--workdir", "/workspace", name}) {
					t.Fatalf("unexpected detached exec target %q", a)
				}
				shells = append(shells, a[11])
			} else if len(a) < 4 || !slices.Equal(a[:4], []string{"exec", "--workdir", "/workspace", name}) {
				t.Fatalf("unexpected exec target %q", a)
			}
		}
	}
	if !slices.Equal(shells, []string{"id", "echo fixture", "cd /etc && ordinary-error", "cd /tmp && ls", "cd / && pwd"}) {
		t.Fatalf("shell args differ: %q", shells)
	}
	assertCleanup(t, calls, name)

}

func TestCanceledActiveDockerInvocationLeavesCleanupToOwner(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	marker := filepath.Join(dir, "started")
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
 exec) if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 & exit 0; fi
 case "$8" in
  incident-launch) shift 4; "$@" >/dev/null || exit 99; : > "$DOCKER_TEST_MARKER"; exec sleep 30;;
  incident-observe|incident-output|incident-release) shift 4; exec "$@";;
 esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("DOCKER_TEST_MARKER", marker)
	c, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		result contract.Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := c.Exec(ctx, contract.Command{Shell: "printf completed"})
		done <- outcome{result, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Docker exec did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	var candidate string
	select {
	case completed := <-done:
		if !errors.Is(completed.err, context.Canceled) || completed.result.ExitCode != -1 || completed.result.JobDirectory == "" {
			t.Fatalf("expected ambiguous canceled capture, got %+v %v", completed.result, completed.err)
		}
		candidate = completed.result.JobDirectory
		t.Cleanup(func() { _ = os.RemoveAll(candidate) })
	case <-time.After(4 * time.Second):
		t.Fatal("cancellation did not complete")
	}
	// The owner still needs the worker for teardown observation with a fresh context.
	for _, args := range recordedArgs(t, log) {
		if args[0] == "rm" {
			t.Fatal("canceled invocation removed worker before owner audit")
		}
	}
	observed, ready, err := c.(contract.JobCollector).ObserveJob(context.Background(), candidate)
	if err != nil || !ready || observed.ExitCode != 0 || observed.Stdout != "completed" {
		t.Fatalf("capture unavailable to teardown audit: %+v ready=%t err=%v", observed, ready, err)
	}
	if err := c.(contract.JobCollector).ReleaseJob(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	assertCleanup(t, recordedArgs(t, log), c.(*container).name)
}
func TestFailedProvisionAttemptsCleanup(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
 run) case "$*" in *--detach*) printf 'daemon could not mount workspace\n' >&2; exit 125;; esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	c, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local"})
	if err == nil || c != nil || !strings.Contains(err.Error(), "docker run failed (exit 125): daemon could not mount workspace") {
		t.Fatalf("wrong provisioning failure: %v %v", c, err)
	}
	calls := recordedArgs(t, log)
	run := findCall(t, calls, func(a []string) bool { return a[0] == "run" && slices.Contains(a, "--detach") })
	i := slices.Index(run, "--name")
	if i < 0 || i+1 >= len(run) {
		t.Fatal("worker name missing")
	}
	assertCleanup(t, calls, run[i+1])
	for _, a := range calls {
		if a[0] == "exec" {
			t.Fatalf("initialized failed worker: %q", a)
		}
	}
}

func TestRejectsNetworkIDAndImageVolumes(t *testing.T) {
	for _, tc := range []struct{ name, network, inspectNetwork, volumes string }{
		{"host ID", "deadbeef", "host host", "null"},
		{"bridge ID", "01234567", "bridge bridge", "null"},
		{"host driver", "diagnostics", "diagnostics host", "null"},
		{"volume image", "none", "", "{\"/data\":{}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$DOCKER_TEST_LOG\"\ncase \"$1\" in network) printf '%s' \"$TEST_NETWORK\" ;; image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf '%s' \"$TEST_VOLUMES\" ;; *) exit 99 ;; esac ;; esac\n"
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("DOCKER_TEST_LOG", log)
			t.Setenv("TEST_NETWORK", tc.inspectNetwork)
			t.Setenv("TEST_VOLUMES", tc.volumes)
			w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local", Network: tc.network})
			want := "operator-managed network is unavailable or unsafe"
			if tc.name == "volume image" {
				want = "worker image must not declare persistent volumes"
			}
			if err == nil || w != nil || err.Error() != want {
				t.Fatalf("wrong rejection: %v, %v; want %q", w, err, want)
			}
			out, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), "run --") {
				t.Fatal("unsafe container was started")
			}
		})
	}
}

func TestNoImplicitRepoCheckout(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$DOCKER_TEST_LOG\"\ncase \"$1\" in image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac ;; exec) case \"$*\" in *clone*|*checkout*) exit 99 ;; esac ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	inv, err := w.Inventory(context.Background())
	if err != nil || len(inv.Revisions) != 0 {
		t.Fatalf("unexpected inventory %+v, %v", inv, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "clone") || strings.Contains(string(data), "checkout") {
		t.Fatal("implicit checkout")
	}
	if !strings.Contains(string(data), "git --version") {
		t.Fatal("Git not checked")
	}
	image := "sha256:" + strings.Repeat("a", 64)
	if !strings.Contains(inv.Environment, "image "+image) || !strings.Contains(string(data), image+" -c exec sleep 86400000") {
		t.Fatalf("inventory must identify image used by worker: %+v", inv)
	}
}

func TestRepositoryFailureIsInventoryGap(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$DOCKER_TEST_LOG\"\ncase \"$1\" in image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac ;; exec) case \"$*\" in *clone*) exit 1 ;; *git*) printf '/usr/bin/git' ;; esac ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local", Tools: []string{"git"}, Repositories: []contract.Repository{{Name: "repo", URL: "https://github.com/example/test"}}, Env: map[string]string{"GH_TOKEN": "secret-fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	inv, err := w.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Revisions) != 0 || !strings.Contains(strings.Join(inv.Access, ";"), "repository repo: clone failed") {
		t.Fatalf("missing gap: %+v", inv)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "rm -rf -- /workspace/repo\n") {
		t.Fatalf("failed clone destination not removed: %s", data)
	}
	if strings.Contains(string(data), "secret-fixture") {
		t.Fatal("credential leaked in Docker argv")
	}
	if !strings.Contains(string(data), "credential.https://github.com.helper=!gh auth git-credential") {
		t.Fatal("GitHub credential helper not configured")
	}
	// The env file referenced in CLI args must already be gone.
	fields := strings.Fields(string(data))
	for i, v := range fields {
		if v == "--env-file" && i+1 < len(fields) {
			if _, err = os.Stat(fields[i+1]); !os.IsNotExist(err) {
				t.Fatalf("env file not deleted: %v", err)
			}
			return
		}
	}
	t.Fatal("no env-file invocation")
}

func TestConfiguredToolsAreProbedWithoutStartingThem(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
 exec) case "$*" in
  *"inventory fixture-present") printf '/usr/local/bin/fixture-present';;
  *"inventory fixture-missing") exit 127;;
  *"inventory fixture-empty") exit 0;;
 esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	names := []string{"fixture-present", "fixture-missing", "fixture-empty"}
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local", Tools: names})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, call := range recordedArgs(t, log) {
		for _, name := range names {
			if slices.Contains(call, name) {
				t.Fatalf("configured CLI launched before inventory: %q", call)
			}
		}
	}
	inv, err := w.Inventory(context.Background())
	if err != nil || len(inv.Tools) != len(names) || inv.Tools["fixture-present"] != "/usr/local/bin/fixture-present" ||
		inv.Tools["fixture-missing"] != contract.ToolUnavailable || inv.Tools["fixture-empty"] != contract.ToolUnavailable {
		t.Fatalf("unexpected generic tool observations: %+v %v", inv, err)
	}
	for _, name := range names {
		probes := 0
		for _, call := range recordedArgs(t, log) {
			if slices.Contains(call, name) {
				if !hasArgs(call, "-c", `command -v -- "$1"`, "inventory", name) {
					t.Fatalf("tool executed instead of being observed: %q", call)
				}
				probes++
			}
		}
		if probes != 1 {
			t.Fatalf("configured tool %q: got %d probes, want one", name, probes)
		}
	}
}

func TestRootWorkerTransportArgumentsAndCommandErrors(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	commandPath := filepath.Join(dir, "command")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac ;;
 exec) case "$*" in *"git --version"*) exit 0;; esac
  if [ "$2" = --detach ]; then test "$#" = 14 || exit 99; printf '%s' "${12}" > "$DOCKER_TEST_COMMAND"; exit 0; fi
  case "$8" in
   incident-launch) printf 'done 0 0\n' ;;
   incident-output) exit 0 ;;
   *) exit 99 ;;
  esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("DOCKER_TEST_COMMAND", commandPath)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local", User: contract.WorkerUserRoot, MaxOutputBytes: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	// More than Linux's maximum single argv length: the OS, not a harness
	// cutoff, rejects this and the next command is still usable.
	for _, command := range []string{"invalid\x00argument", strings.Repeat("x", 1<<20)} {
		res, err := w.Exec(context.Background(), contract.Command{Shell: command})
		if err != nil || res.ExitCode != 126 || res.Stderr == "" {
			t.Fatalf("expected ordinary invocation error, got %+v %v", res, err)
		}
	}
	shell := `cd /tmp && printf '%s\n' 'spaces; $(not-host-expanded)'
printf 'second'`
	res, err := w.Exec(context.Background(), contract.Command{Shell: shell})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("worker did not survive command error: %+v %v", res, err)
	}
	passed, err := os.ReadFile(commandPath)
	if err != nil || string(passed) != shell {
		t.Fatalf("shell command was modified: got %q, want %q, error %v", passed, shell, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--tmpfs", "--read-only", "--cap-drop", "--pids-limit", "--memory=", "--memory-swap=", "--cpus=", "--ulimit", "--volume ", "--mount", "--privileged"} {
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, "--detach") {
				continue
			}
			if strings.Contains(line, flag) {
				t.Errorf("unexpected root-worker flag %q: %s", flag, line)
			}
		}
	}
}

// Clone provides only the default branch locally. A requested non-default
// branch must resolve through origin, with a complete SHA even at a 1-byte
// model output budget.
func TestRepositoryRevisionResolution(t *testing.T) {
	for _, tc := range []struct {
		name, revision, mode     string
		remote, available, fatal bool
	}{
		{"remote branch", "release", "remote", true, true, false},
		{"explicit branch", "refs/heads/release", "remote", true, true, false},
		{"exact tag", "v1", "exact", false, true, false},
		{"default head", "", "exact", false, true, false},
		{"truncated", "v1", "truncated", false, false, false},
		{"malformed", "v1", "malformed", false, false, false},
		{"wrong HEAD", "v1", "mismatch", false, false, false},
		{"cleanup failure", "v1", "cleanup-failed", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac;;
 exec) case "$*" in
  *'rev-parse'*'refs/remotes/origin/release^{commit}'*) printf '%s\n' "$TEST_REVISION";;
  *'rev-parse'*'HEAD^{commit}'*) case "$TEST_MODE" in mismatch|cleanup-failed) printf '%s\n' "$TEST_WRONG_HEAD";; *) printf '%s\n' "$TEST_REVISION";; esac;;
  *'rm -rf -- /workspace/repo'*) if [ "$TEST_MODE" = cleanup-failed ]; then exit 1; fi;;
  *rev-parse*) case "$TEST_MODE" in
   remote) exit 1;;
   truncated) printf '%s\n' "$TEST_REVISION"; head -c 300000 /dev/zero >&2;;
   malformed) printf 'not-a-revision';;
   *) printf '%s\n' "$TEST_REVISION";;
  esac;;
 esac;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("DOCKER_TEST_LOG", log)
			t.Setenv("TEST_MODE", tc.mode)
			commit := strings.Repeat("b", 40)
			t.Setenv("TEST_REVISION", commit)
			t.Setenv("TEST_WRONG_HEAD", strings.Repeat("c", 40))
			w, err := New().Provision(context.Background(), contract.WorkerSpec{
				Image: "approved:local", MaxOutputBytes: 1,
				Repositories: []contract.Repository{{Name: "repo", URL: "file:///fixtures/repo", Revision: tc.revision}},
			})
			if tc.fatal {
				if w != nil || err == nil || !strings.Contains(err.Error(), "cannot remove unverified checkout") {
					t.Fatalf("failed cleanup incorrectly allowed provisioning: worker=%v err=%v", w, err)
				}
				data, readErr := os.ReadFile(log)
				if readErr != nil {
					t.Fatal(readErr)
				}
				var workerName string
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "run ") && strings.Contains(line, "--detach --name ") {
						workerName = strings.Fields(strings.SplitN(line, "--detach --name ", 2)[1])[0]
					}
				}
				if workerName == "" || strings.Count(string(data), "rm --force --volumes "+workerName+"\n") != 1 {
					t.Fatalf("expected one cleanup of provisioned worker, calls: %s", data)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			inv, err := w.Inventory(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := inv.Revisions["repo"]; (tc.available && got != commit) || (!tc.available && got != "") {
				t.Fatalf("unexpected revision: %q", got)
			}
			if tc.mode == "mismatch" && !strings.Contains(strings.Join(inv.Access, ";"), "checked-out revision does not match requested revision") {
				t.Fatalf("missing mismatch explanation: %+v", inv)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			calls := string(data)
			if strings.Contains(calls, "refs/remotes/origin/release^{commit}") != tc.remote {
				t.Fatalf("unexpected remote resolution: %s", calls)
			}
			if tc.revision != "" && tc.available && !strings.Contains(calls, "checkout --detach "+commit) {
				t.Fatalf("checkout did not use complete revision: %s", calls)
			}
			if !tc.available && !strings.Contains(calls, "rm -rf -- /workspace/repo") {
				t.Fatalf("unverified repo retained: %s", calls)
			}
		})
	}
}

func TestCanceledGitProbeRemoved(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
if [ "$1" = run ]; then exec sleep 30; fi
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := needsGit(ctx, "sha256:"+strings.Repeat("a", 64), "10001", "test-run")
		done <- err
	}()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var run string
	for run == "" {
		select {
		case <-timer.C:
			t.Fatal("Git probe did not start")
		case <-ticker.C:
			data, _ := os.ReadFile(log)
			if strings.Contains(string(data), "git --version") {
				run = strings.TrimSpace(string(data))
			}
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected Git probe result %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Git probe cancellation did not finish")
	}
	fields := strings.Fields(run)
	var name string
	for i, f := range fields {
		if f == "--name" && i+1 < len(fields) {
			name = fields[i+1]
		}
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "incident-probe-") || !strings.Contains(run, "--label incident.harness.worker=true") || !strings.Contains(run, "--label incident.harness.run=test-run") || !strings.Contains(string(data), "rm --force --volumes "+name) {
		t.Fatalf("probe not labeled or removed by exact name: %s", data)
	}
}

func TestInventoryIndependentOfModelOutputLimit(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
    *PRETTY_NAME*) printf 'Debian GNU/Linux 12\n' ;;
    *'command -v'*) printf '/usr/bin/git\n' ;;
    *) exit 99 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	c := &container{name: "test-worker", spec: contract.WorkerSpec{
		Workspace: contract.WorkerWorkspace, Shell: "/bin/sh",
		Tools: []string{"git"}, MaxOutputBytes: 1,
	}}
	inv, err := c.Inventory(context.Background())
	if err != nil || !strings.HasPrefix(inv.Environment, "Debian GNU/Linux 12;") || inv.Tools["git"] != "/usr/bin/git" {
		t.Fatalf("inventory was truncated: %+v %v", inv, err)
	}
}

func TestInitializeFailureReleasesWorkerOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
    image) case "$4" in
        '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';;
        '{{json .Config.Volumes}}') printf 'null';;
        *) exit 99;;
    esac;;
    run) exit 0;;
    exec) exit 1;;
    rm) exit 0;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local"})
	if err == nil || w != nil {
		t.Fatal("failed initialization returned a worker")
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(calls), "rm --force --volumes incident-") != 1 {
		t.Fatalf("expected exactly one cleanup attempt: %s", calls)
	}
}

func TestRepositorySourceValidation(t *testing.T) {
	for _, tc := range []struct {
		url, revision, wantError string
	}{
		{"https://example.invalid/repo", "refs/heads/main", ""},
		{"file:///fixtures/app", "", ""},
		{"ssh://example.invalid/repo", "", "repository URL"},
		{"https:///repo", "", "repository URL"},
		{"file:///fixtures/../app", "", "repository URL"},
		{"https://example.invalid/repo", "bad revision", "invalid repository revision"},
	} {
		t.Run(tc.url+"/"+tc.revision, func(t *testing.T) {
			err := contract.ValidateWorkerSpec(contract.WorkerSpec{Image: "approved:local", Repositories: []contract.Repository{{Name: "repo", URL: tc.url, Revision: tc.revision}}})
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestConfiguredRepositoryDescriptionsMatchCheckout(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
printf 'Linux\n'
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	c := &container{name: "test-worker", spec: contract.WorkerSpec{
		Workspace: contract.WorkerWorkspace, Shell: "/bin/sh",
		Repositories: []contract.Repository{
			{Name: "app", Description: "API source"},
			{Name: "infra", Description: "Terraform modules"},
			{Name: "unavailable", Description: "Missing checkout"},
		},
	}, revisions: map[string]string{"app": "abc", "infra": "def"}}
	inv, err := c.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.RepositoryDescriptions) != 2 || inv.RepositoryDescriptions["app"] != "API source" ||
		inv.RepositoryDescriptions["infra"] != "Terraform modules" {
		t.Fatalf("configured checkout descriptions: %+v", inv.RepositoryDescriptions)
	}
}

func TestCloneFailureCleanupFailureStopsProvisioning(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in
  '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';;
  '{{json .Config.Volumes}}') printf 'null';;
  *) exit 99;;
 esac;;
 exec) case "$*" in
  *clone*) exit 1;;
  *'rm -rf -- /workspace/repo') exit 1;;
 esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "approved:local", Repositories: []contract.Repository{{Name: "repo", URL: "file:///fixtures/repo"}}})
	if w != nil || err == nil || !strings.Contains(err.Error(), "repository repo: clone failed; cannot remove unverified checkout") {
		t.Fatalf("expected provisioning failure, worker=%v err=%v", w, err)
	}
	data, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	calls := string(data)
	var workerName string
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "run ") && strings.Contains(line, "--detach --name ") {
			workerName = strings.Fields(strings.SplitN(line, "--detach --name ", 2)[1])[0]
		}
	}
	if workerName == "" || !strings.Contains(calls, "exec --workdir /workspace "+workerName+" rm -rf -- /workspace/repo\n") || strings.Count(calls, "rm --force --volumes "+workerName+"\n") != 1 {
		t.Fatalf("expected exact destination removal and one worker cleanup: %s", data)
	}
}

func TestExistingRepositoryDestinationIsNotRemoved(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in
  '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';;
  '{{json .Config.Volumes}}') printf 'null';;
  *) exit 99;;
 esac;;
 exec) case "$*" in
  *'mkdir -- /workspace/repo') exit 1;;
  *clone*) exit 1;;
 esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "approved:local", Repositories: []contract.Repository{{Name: "repo", URL: "file:///fixtures/repo"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	inv, err := w.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Revisions) != 0 || !strings.Contains(strings.Join(inv.Access, ";"), "repository repo: checkout destination unavailable") {
		t.Fatalf("missing destination gap: %+v", inv)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "git clone") || strings.Contains(string(data), "clone --no-recurse") || strings.Contains(string(data), "rm -rf -- /workspace/repo") {
		t.Fatalf("preexisting destination was used or removed: %s", data)
	}
}

func TestStartWithConfiguredShellAndBoundedFailureDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
	}{
		{"complete", "mount setup failed", "mount setup failed"},
		{"truncated", strings.Repeat("private-fixture", contract.DefaultOutputBytes), "output truncated; diagnostics withheld"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			file := filepath.Join(dir, "diagnostic")
			if err := os.WriteFile(file, []byte(tc.output), 0600); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case $4 in
  '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';;
  '{{json .Config.Volumes}}') printf 'null';;
  *) exit 99;;
 esac;;
 run) case "$*" in *--detach*) cat "$DOCKER_TEST_DIAGNOSTIC" >&2; exit 125;; esac;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("DOCKER_TEST_LOG", log)
			t.Setenv("DOCKER_TEST_DIAGNOSTIC", file)
			w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "approved:local", Shell: "/bin/sh"})
			if err == nil || w != nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-fixture") {
				t.Fatalf("unexpected worker or diagnostic: %v %v", w, err)
			}
			calls := recordedArgs(t, log)
			run := findCall(t, calls, func(a []string) bool { return a[0] == "run" && slices.Contains(a, "--detach") })
			if !slices.Contains(run, "--entrypoint=/bin/sh") || !slices.Equal(run[len(run)-2:], []string{"-c", "exec sleep 86400000"}) {
				t.Fatalf("idle start ignored configured shell: %q", run)
			}
			i := slices.Index(run, "--name")
			assertCleanup(t, calls, run[i+1])
		})
	}
}

func TestConfiguredGitHubTokenRequiresHelperBeforeCheckout(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
 exec) case "$*" in *"command -v gh"*) exit 127;; esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{Image: "incident-worker:local",
		Env:          map[string]string{"GH_TOKEN": "test-value"},
		Repositories: []contract.Repository{{Name: "fixture", URL: "https://github.com/example/fixture"}},
	})
	if err == nil || w != nil || !strings.Contains(err.Error(), "requires the gh credential helper") {
		t.Fatalf("missing helper failure not explicit: %v %v", w, err)
	}
	calls := recordedArgs(t, log)
	run := findCall(t, calls, func(a []string) bool { return a[0] == "run" && slices.Contains(a, "--detach") })
	for _, a := range calls {
		if a[0] == "exec" && slices.Contains(a, "clone") {
			t.Fatal("checkout attempted before helper validation")
		}
	}
	i := slices.Index(run, "--name")
	assertCleanup(t, calls, run[i+1])
}
