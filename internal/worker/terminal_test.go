package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func waitStatusFile(t *testing.T, dir string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join(dir, "status"))
		if err == nil {
			code, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return code
		}
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("command did not write its exit status")
	return -1
}

// Start the actual supervisor as a foreground child, like Docker detached
// exec, then run the exact polling shell. No async-list signal semantics are
// introduced by a test wrapper.
func launchLocal(ctx context.Context, env []string, dir, command, polls, limit, captureLimit string) ([]byte, error) {
	supervisor := exec.CommandContext(ctx, "/bin/sh", "-c", superviseCommand, "incident-supervise", dir, "/bin/sh", command, limit, captureLimit)
	supervisor.Env = env
	if err := supervisor.Start(); err != nil {
		return nil, err
	}
	go func() { _ = supervisor.Wait() }()
	poll := exec.CommandContext(ctx, "/bin/sh", "-c", launchCommand, "incident-launch", dir, polls)
	poll.Env = env
	return poll.CombinedOutput()
}

// Execute the actual POSIX launcher in the local shells as a unit test. The
// Docker integration suite separately verifies the behavior in real workers.
func TestShellSupervisorCanInterruptWithoutSetsid(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			testShellSupervisorWithoutSetsid(t, sig)
		})
	}
}

func testShellSupervisorWithoutSetsid(t *testing.T, sig syscall.Signal) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "job")
	bin := t.TempDir()
	for _, utility := range []string{"mkdir", "mv", "sleep", "mkfifo", "dd", "wc", "cat", "rm"} {
		p, err := exec.LookPath(utility)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(bin, utility)); err != nil {
			t.Fatal(err)
		}
	}
	// An intentionally minimal PATH exercises the no-setsid fallback. The
	// supervisor only relies on shell builtins and these baseline utilities.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, append(os.Environ(), "PATH="+bin), dir, "printf before; exec sleep 120", "2", "1024", "1025")
	if err != nil {
		t.Fatalf("launch: %v: %s", err, raw)
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 3 || fields[0] != jobRunning || fields[2] != "0" {
		t.Fatalf("expected running PID without process group: %q", raw)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid <= 1 {
		t.Fatalf("invalid process identity: %q", raw)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(dir, "status")); os.IsNotExist(err) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	})
	if _, err := os.Stat(filepath.Join(dir, "stdout")); !os.IsNotExist(err) {
		t.Fatalf("incomplete stdout was published: %v", err)
	}
	if err := syscall.Kill(pid, sig); err != nil {
		t.Fatal(err)
	}
	if code := waitStatusFile(t, dir); code != 128+int(sig) {
		t.Fatalf("expected signal exit, got %d", code)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", readCommandOutput, "incident-output", dir, "1025")
	cmd.Env = append(os.Environ(), "PATH="+bin)
	b, err := cmd.CombinedOutput()
	if err != nil || string(b) != "before" {
		t.Fatalf("completed stdout unavailable without head: %q %v", b, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("capture collector removed uncommitted result: %v", err)
	}
}

// The fake Docker executable is a local transport shim, not a simulation of
// command execution; it invokes the exact shell and launcher arguments. No
// user or benchmark commands are used in this unit test.
func TestTerminalReturnsControlAndKeepsProcess(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid absent; fallback is covered separately")
	}
	workspace := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
case "$1" in
 exec)
 cd "$DOCKER_TEST_WORKSPACE" || exit 1
 umask 027
 if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 & exit 0; fi
 shift 4; exec "$@" ;;
 rm) exit 0 ;;
 *) exit 99 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_WORKSPACE", workspace)
	c := &container{name: "local-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/bash", MaxOutputBytes: 1024}}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	quick, err := c.Exec(ctx, contract.Command{Shell: `printf 'normal\n'; printf 'error\n' >&2; exit 7`})
	if err != nil || quick.Running || quick.JobDirectory != "" || quick.CompletedCapture == "" || quick.ExitCode != 7 || quick.Stdout != "normal\n" || quick.Stderr != "error\n" {
		t.Fatalf("quick command changed: %+v %v", quick, err)
	}
	release := func(result contract.Result) {
		t.Helper()
		if result.CompletedCapture == "" {
			t.Fatal("completed capture handle missing")
		}
		t.Cleanup(func() { _ = os.RemoveAll(result.CompletedCapture) })
		if _, err := os.Stat(result.CompletedCapture); err != nil {
			t.Fatalf("capture removed before caller released it: %v", err)
		}
		if err := c.ReleaseJob(ctx, result.CompletedCapture); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(result.CompletedCapture); !os.IsNotExist(err) {
			t.Fatalf("capture remains after release: %v", err)
		}
	}
	release(quick)
	mode, err := c.Exec(ctx, contract.Command{Shell: `touch created; stat -c %a created`})
	if err != nil || mode.ExitCode != 0 || mode.Stdout != "640\n" {
		t.Fatalf("launcher changed command umask: %+v %v", mode, err)
	}
	release(mode)
	large, err := c.Exec(ctx, contract.Command{Shell: `printf '%02048d' 0`})
	if err != nil || !large.Truncated || large.Stdout != "" || large.ExitCode != 0 {
		t.Fatalf("worker output boundary changed: %+v %v", large, err)
	}
	release(large)
	both, err := c.Exec(ctx, contract.Command{Shell: `printf '%0800d' 0; printf '%0800d' 0 >&2`})
	if err != nil || both.Truncated || len(both.Stdout) != 800 || len(both.Stderr) != 800 {
		t.Fatalf("individually complete streams prematurely truncated: %+v %v", both, err)
	}
	release(both)
	start := time.Now()
	running, err := c.Exec(ctx, contract.Command{Shell: `printf 'before\n'; printf 'early error\n' >&2; sleep 8; printf 'after\n'; exit 4`})
	if err != nil || !running.Running || running.ExitCode != -1 || !running.ProcessGroup || running.PID <= 1 || running.JobDirectory == "" {
		t.Fatalf("long command did not return as running: %+v %v", running, err)
	}
	if time.Since(start) >= 8*time.Second {
		t.Fatal("long command held the terminal until completion")
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(running.JobDirectory, "status")); os.IsNotExist(err) {
			_ = syscall.Kill(-running.PID, syscall.SIGTERM)
		}
		_ = os.RemoveAll(running.JobDirectory)
	})
	if running.Stdout != "" || running.Stderr != "" {
		t.Fatal("automatic incomplete stream snapshot could split a secret")
	}
	other, err := c.Exec(ctx, contract.Command{Shell: fmt.Sprintf(`test ! -e %s/stdout && test ! -e %s/stderr && test ! -e %s/status && printf available`, running.JobDirectory, running.JobDirectory, running.JobDirectory)})
	if err != nil || other.Running || other.ExitCode != 0 || other.Stdout != "available" || other.Stderr != "" {
		t.Fatalf("worker not usable during background command: %+v %v", other, err)
	}
	release(other)
	observed, ready, err := c.ObserveJob(ctx, running.JobDirectory)
	if err != nil || ready || observed.ExitCode != -1 {
		t.Fatalf("open output collected before completion: %+v ready=%t err=%v", observed, ready, err)
	}
	if err := c.ReleaseJob(ctx, running.JobDirectory); err == nil {
		t.Fatal("release accepted an unfinished job")
	}
	if code := waitStatusFile(t, running.JobDirectory); code != 4 {
		t.Fatalf("command did not finish normally: %d", code)
	}
	final, err := c.Exec(ctx, contract.Command{Shell: fmt.Sprintf(`cat %s/stdout; cat %s/status`, running.JobDirectory, running.JobDirectory)})
	if err != nil || final.ExitCode != 0 || final.Stdout != "before\nafter\n4\n" {
		t.Fatalf("completed output or status unavailable: %+v %v", final, err)
	}
	release(final)
	collected, ready, err := c.ObserveJob(ctx, running.JobDirectory)
	if err != nil || !ready || collected.ExitCode != 4 || collected.Stdout != "before\nafter\n" || collected.Stderr != "early error\n" || collected.Duration < 7900*time.Millisecond || collected.Duration > 9*time.Second {
		t.Fatalf("final collection mismatch: %+v ready=%t err=%v", collected, ready, err)
	}
	if _, err := os.Stat(running.JobDirectory); err != nil {
		t.Fatalf("observation removed uncommitted capture: %v", err)
	}
	if err := c.ReleaseJob(ctx, running.JobDirectory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(running.JobDirectory); !os.IsNotExist(err) {
		t.Fatalf("released directory remains: %v", err)
	}
	long, err := c.Exec(ctx, contract.Command{Shell: `sleep 120; printf unreachable`})
	if err != nil || !long.Running || !long.ProcessGroup || long.PID <= 1 {
		t.Fatalf("expected running process group: %+v %v", long, err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(long.JobDirectory, "status")); os.IsNotExist(err) {
			_ = syscall.Kill(-long.PID, syscall.SIGTERM)
		}
		_ = os.RemoveAll(long.JobDirectory)
	})
	stop, err := c.Exec(ctx, contract.Command{Shell: fmt.Sprintf("kill -TERM -%d", long.PID)})
	if err != nil || stop.ExitCode != 0 {
		t.Fatalf("ordinary shell could not interrupt process group: %+v %v", stop, err)
	}
	release(stop)
	if code := waitStatusFile(t, long.JobDirectory); code != 143 {
		t.Fatalf("expected signal exit: %d", code)
	}
}

func TestShellSupervisorBoundsBothStreamsAndDrains(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, nil, dir, `printf '%0100000d' 0; printf '%0100000d' 0 >&2; exit 7`, "20", "64", "65")
	if err != nil || !strings.HasPrefix(string(raw), "done 7 ") {
		t.Fatalf("commands must keep running after crossing output cap: %q %v", raw, err)
	}
	for _, file := range []string{"stdout", "stderr"} {
		for _, name := range []string{file, file + ".partial"} {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("truncated %s was not withheld: %v", name, err)
			}
		}
		marker, err := os.ReadFile(filepath.Join(dir, file+".truncated"))
		if err != nil || string(marker) != "output truncated at 64 bytes\n" {
			t.Fatalf("%s truncation marker %q: %v", file, marker, err)
		}
	}
}

func TestTerminalLauncherFailureIsRecoverableButTransportFailureIsNot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
case "$DOCKER_TEST_FAILURE" in
    setup)
        if [ "$2" = --detach ]; then shift 5; mkdir "$5"; printf 'fixture setup failure\n' > "$5/launch.failed"; exit 0; fi
        shift 4; exec "$@" ;;
    removed)
        if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$1" "$2" "$3" "$4" "$5" "$6" "rm -rf -- '$5'" "$8" "$9" </dev/null >/dev/null 2>&1 & exit 0; fi
        shift 4; exec "$@" ;;
    transport)
        printf 'Error response from daemon: worker not found\n' >&2
        exit 125 ;;
    *) exit 99 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c := &container{name: "failure-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/bash", MaxOutputBytes: 1024}}
	t.Setenv("DOCKER_TEST_FAILURE", "setup")
	result, err := c.Exec(context.Background(), contract.Command{Shell: "never-started"})
	if err != nil || result.ExitCode != launcherExit || result.JobDirectory != "" || result.CompletedCapture != "" || !strings.Contains(result.Stderr, "fixture setup failure") {
		t.Fatalf("expected definite setup failure: %+v %v", result, err)
	}
	t.Setenv("DOCKER_TEST_FAILURE", "removed")
	result, err = c.Exec(context.Background(), contract.Command{Shell: "remove-own-job"})
	if err == nil || result.ExitCode != -1 || !validJobDirectory(result.JobDirectory) {
		t.Fatalf("post-launch removal must remain uncertain: %+v %v", result, err)
	}
	t.Setenv("DOCKER_TEST_FAILURE", "transport")
	result, err = c.Exec(context.Background(), contract.Command{Shell: "true"})
	if err == nil || result.ExitCode != -1 || !validJobDirectory(result.JobDirectory) {
		t.Fatalf("Docker transport failure must preserve an uncertain candidate: %+v %v", result, err)
	}
}

func TestShellSupervisorDoesNotWaitForBackgroundChild(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	// The background child inherits the stdout/stderr pipes. It must not
	// prevent the foreground shell's status from becoming available.
	raw, err := launchLocal(ctx, nil, dir, `sleep 2 & printf 'foreground'; exit 9`, "20", "64", "65")
	if err != nil || !strings.HasPrefix(string(raw), "pending 9 ") || time.Since(start) >= 2*time.Second {
		t.Fatalf("background child delayed exit: %q %v (%s)", raw, err, time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(dir, "stdout")); !os.IsNotExist(err) {
		t.Fatalf("foreground output published while child holds pipe: %v", err)
	}
}

func TestTerminalPreservesOpenCaptureWithoutReturningPartialOutput(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
test "$1" = exec || exit 99
if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 & exit 0; fi
shift 4
exec "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c := &container{name: "local-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/bash", MaxOutputBytes: 1024}}
	r, err := c.Exec(context.Background(), contract.Command{Shell: `printf 'initial-'; (sleep 2; printf 'later') & exit 9`})
	if r.JobDirectory != "" {
		t.Cleanup(func() { _ = os.RemoveAll(r.JobDirectory) })
	}
	if err != nil || r.Running || r.ExitCode != 9 || r.JobDirectory == "" || r.Stdout != "" || !strings.Contains(r.Stderr, "capture") {
		t.Fatalf("expected completed foreground with retained output handle, not partial stdout: %+v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(r.JobDirectory, "stdout")); !os.IsNotExist(err) {
		t.Fatalf("incomplete output published: %v", err)
	}
	incomplete, ready, err := c.ObserveJob(context.Background(), r.JobDirectory)
	if err != nil || ready || incomplete.ExitCode != 9 || incomplete.Stdout != "" {
		t.Fatalf("incomplete output collected or lost status: %+v %t %v", incomplete, ready, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(r.JobDirectory, "stdout"))
		_, stdoutDone := os.Stat(filepath.Join(r.JobDirectory, "stdout.done"))
		_, stderrDone := os.Stat(filepath.Join(r.JobDirectory, "stderr.done"))
		if string(b) == "initial-later" && stdoutDone == nil && stderrDone == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("later output unavailable")
}

func TestShellSupervisorReportsStatusPublicationFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	bin := t.TempDir()
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mv"), []byte("#!/bin/sh\ncase \"$2\" in */status) exit 1;; esac\nexec "+realMv+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH")), dir, "exit 9", "20", "64", "65")
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != launcherExit || strings.Contains(string(raw), "failed") {
		t.Fatalf("expected uncertain post-launch status publication failure, got %q %v", raw, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "status.failed")); err != nil || !strings.Contains(string(b), "publish worker exit status") {
		t.Fatalf("status failure marker missing: %q %v", b, err)
	}
}

// The exact shell launcher and terminal collection helpers observe several
// issued handles without deleting evidence until the caller releases each one.
func TestMultipleCompletedCaptureReclamation(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
test "$1" = exec || exit 99
if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 & exit 0; fi
shift 4
exec "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c := &container{name: "local-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/sh", MaxOutputBytes: 64}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type issued struct {
		dir, expected string
		code          int
	}
	var jobs []issued
	for i := 0; i < 3; i++ {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			t.Fatal(err)
		}
		dir := jobDirectoryPrefix + hex.EncodeToString(id[:])
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		expected := fmt.Sprintf("job-%d", i)
		code := i + 3
		command := fmt.Sprintf("sleep 1; printf %s; exit %d", expected, code)
		output, err := launchLocal(ctx, nil, dir, command, "2", "64", "65")
		if err != nil || !strings.HasPrefix(string(output), "running ") {
			t.Fatalf("job %d failed to start: %q %v", i, output, err)
		}
		jobs = append(jobs, issued{dir, expected, code})
	}
	for _, job := range jobs {
		if code := waitStatusFile(t, job.dir); code != job.code {
			t.Fatalf("status %d for %s", code, job.dir)
		}
		observed, ready, err := c.ObserveJob(ctx, job.dir)
		if err != nil || !ready || observed.Stdout != job.expected || observed.ExitCode != job.code {
			t.Fatalf("wrong completed capture: %+v ready=%t err=%v", observed, ready, err)
		}
		if raw, err := os.ReadFile(filepath.Join(job.dir, "stdout")); err != nil || string(raw) != job.expected {
			t.Fatalf("observation removed unpublished capture: %q %v", raw, err)
		}
		if err := c.ReleaseJob(ctx, job.dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(job.dir); !os.IsNotExist(err) {
			t.Fatalf("completed capture not reclaimed: %v", err)
		}
		result, ready, err := c.ObserveJob(ctx, job.dir)
		if err == nil || !strings.Contains(err.Error(), "directory missing") || ready || result.ExitCode != -1 {
			t.Fatalf("missing metadata misreported: %+v ready=%t err=%v", result, ready, err)
		}
	}
}

// Execute the actual launcher, then simulate corrupt or lost metadata on the
// transport. Even where the transport returns a nonzero status without a Go
// error, teardown can find the capture without assuming the command completed.
func TestAmbiguousLaunchMetadataRetainsCandidateCapture(t *testing.T) {
	bin := t.TempDir()
	shim := `#!/bin/sh
test "$1" = exec || exit 99
if [ "$2" = --detach ]; then shift 5; env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 & exit 0; fi
shift 4
case "$4" in
 incident-launch)
   "$@" >/dev/null || exit 99
   case "$DOCKER_TEST_METADATA" in
     nonzero) printf transport >&2; exit 125;;
     truncated) printf '%0*d' "$DOCKER_TEST_CAP" 0;;
     invalid-status) printf 'done 999 0';;
     invalid-identity) printf 'running 0 9';;
     malformed) printf 'unknown metadata';;
   esac;;
 *) exec "$@";;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_CAP", strconv.Itoa(contract.DefaultOutputBytes+1))
	c := &container{name: "metadata-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/sh", MaxOutputBytes: 1024}}
	for _, mode := range []string{"nonzero", "truncated", "invalid-status", "invalid-identity", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DOCKER_TEST_METADATA", mode)
			result, err := c.Exec(context.Background(), contract.Command{Shell: "printf fixture-result"})
			if err == nil || result.ExitCode != -1 || result.Running || !validJobDirectory(result.JobDirectory) || result.CompletedCapture != "" {
				t.Fatalf("ambiguous metadata was not retained: %+v %v", result, err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(result.JobDirectory) })
			observed, ready, err := c.ObserveJob(context.Background(), result.JobDirectory)
			if err != nil || !ready || observed.ExitCode != 0 || observed.Stdout != "fixture-result" {
				t.Fatalf("capture lost after ambiguous metadata: %+v ready=%t err=%v", observed, ready, err)
			}
			if err := c.ReleaseJob(context.Background(), result.JobDirectory); err != nil {
				t.Fatal(err)
			}
		})
	}
	// E2BIG is a definite local argv rejection: no launcher was started.
	result, err := c.Exec(context.Background(), contract.Command{Shell: strings.Repeat("x", 1<<20)})
	if err != nil || result.ExitCode != 126 || result.JobDirectory != "" || result.CompletedCapture != "" {
		t.Fatalf("local argv rejection incorrectly claimed a candidate: %+v %v", result, err)
	}
}

// A failed capture must not be mistaken for a still-open stream, and even
// when only one stream fails we must not return partial output as evidence.
func TestTerminalCaptureFailureReportedWithKnownExit(t *testing.T) {
	bin := t.TempDir()
	handleFile := filepath.Join(bin, "handle")
	if err := os.WriteFile(filepath.Join(bin, "head"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
test "$1" = exec || exit 99
if [ "$2" = --detach ]; then
  shift 5
  printf '%s' "$5" > "$DOCKER_TEST_HANDLE"
  env --default-signal=INT,QUIT "$@" </dev/null >/dev/null 2>&1 &
  exit 0
fi
shift 4
exec "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_HANDLE", handleFile)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := &container{name: "capture-failure-shim", spec: contract.WorkerSpec{Workspace: contract.WorkerWorkspace, Shell: "/bin/sh", MaxOutputBytes: 1024}}
	fg, err := c.Exec(ctx, contract.Command{Shell: "printf withheld; printf withheld >&2; exit 7"})
	if err != nil || fg.Running || fg.ExitCode != 7 || fg.Stdout != "" || fg.Stderr != captureFailedMessage || fg.CompletedCapture != "" || fg.JobDirectory != "" {
		t.Fatalf("foreground capture failure misreported: %+v %v", fg, err)
	}
	handle, err := os.ReadFile(handleFile)
	if err != nil || !validJobDirectory(string(handle)) {
		t.Fatalf("missing actual foreground capture path: %q %v", handle, err)
	}
	dir := string(handle)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if _, err := os.Stat(filepath.Join(dir, "stdout.failed")); err != nil {
		t.Fatalf("capture failure was not created: %v", err)
	}
	if err := c.ReleaseJob(ctx, dir); err == nil {
		t.Fatal("failed capture must be left to worker owner cleanup")
	}

	// Force the running phase using the actual launcher and a short
	// observation window, then observe the definitive failure after exit.
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	asyncDir := jobDirectoryPrefix + hex.EncodeToString(id[:])
	t.Cleanup(func() { _ = os.RemoveAll(asyncDir) })
	raw, err := launchLocal(ctx, nil, asyncDir, "sleep 1; printf withheld; printf withheld >&2; exit 9", "2", "1024", "1025")
	if err != nil || !strings.HasPrefix(string(raw), "running ") {
		t.Fatalf("async command did not enter running state: %q %v", raw, err)
	}
	if code := waitStatusFile(t, asyncDir); code != 9 {
		t.Fatalf("unexpected command exit: %d", code)
	}
	observed, ready, err := c.ObserveJob(ctx, asyncDir)
	if err == nil || err.Error() != captureFailedMessage || !ready || observed.ExitCode != 9 || observed.Stdout != "" || observed.Stderr != "" {
		t.Fatalf("async capture failure misreported: %+v ready=%t err=%v", observed, ready, err)
	}
	if err := c.ReleaseJob(ctx, asyncDir); err == nil {
		t.Fatal("failed async capture must be left to worker owner cleanup")
	}
}

// A Go-launched foreground supervisor models Docker detached exec's signal
// ownership without an intervening asynchronous shell list. Bash and dash
// both exercise the exact production supervisor, poller and command wrapper.
func TestForegroundSupervisorPreservesSignalDispositions(t *testing.T) {
	for _, shell := range []string{"/bin/sh", "/bin/bash"} {
		for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGQUIT} {
			t.Run(filepath.Base(shell)+"/"+signal.String(), func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "job")
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				supervisor := exec.CommandContext(ctx, shell, "-c", superviseCommand, "incident-supervise", dir, shell, "printf signal-fixture; exec sleep 120", "1024", "1025")
				if err := supervisor.Start(); err != nil {
					t.Fatal(err)
				}
				go func() { _ = supervisor.Wait() }()
				raw, err := exec.CommandContext(ctx, shell, "-c", launchCommand, "incident-launch", dir, "3").CombinedOutput()
				fields := strings.Fields(string(raw))
				if err != nil || len(fields) != 3 || fields[0] != jobRunning {
					t.Fatalf("did not start foreground command: %q %v", raw, err)
				}
				pid, err := strconv.Atoi(fields[1])
				if err != nil || pid <= 1 {
					t.Fatalf("invalid command PID: %q %v", raw, err)
				}
				target := pid
				if fields[2] == "1" {
					target = -pid
				}
				t.Cleanup(func() {
					if _, err := os.Stat(filepath.Join(dir, "status")); os.IsNotExist(err) {
						_ = syscall.Kill(target, syscall.SIGTERM)
					}
				})
				if err := syscall.Kill(target, signal); err != nil {
					t.Fatal(err)
				}
				if code := waitStatusFile(t, dir); code != 128+int(signal) {
					t.Fatalf("signal ignored or supervisor interrupted: want %d, got %d", 128+int(signal), code)
				}
				if _, err := os.Stat(filepath.Join(dir, "stdout.done")); err != nil {
					t.Fatalf("supervisor failed after command signal: %v", err)
				}
				output, err := os.ReadFile(filepath.Join(dir, "stdout"))
				stderr, stderrErr := os.ReadFile(filepath.Join(dir, "stderr"))
				if err != nil || stderrErr != nil || string(output) != "signal-fixture" || len(stderr) != 0 {
					t.Fatalf("signal altered captured output: stdout=%q stderr=%q errors=%v,%v", output, stderr, err, stderrErr)
				}
			})
		}
	}
}

func TestMeasuredDurationExcludesLateCaptureObservation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, nil, dir, "sleep 1.2; printf timed", "2", "1024", "1025")
	if err != nil || !strings.HasPrefix(string(raw), "running ") {
		t.Fatalf("test job did not return as running: %q %v", raw, err)
	}
	if code := waitStatusFile(t, dir); code != 0 {
		t.Fatalf("unexpected exit %d", code)
	}
	// Observe considerably after completion. Measuring at collection time
	// instead of command exit would fail this tolerance.
	time.Sleep(time.Second)
	raw, err = exec.CommandContext(ctx, "/bin/sh", "-c", observeCommand, "incident-observe", dir).CombinedOutput()
	fields := strings.Fields(string(raw))
	if err != nil || len(fields) != 3 || fields[0] != jobDone || fields[1] != "0" {
		t.Fatalf("completed metadata invalid: %q %v", raw, err)
	}
	duration, err := captureDuration(fields[2])
	if err != nil || duration < 1150*time.Millisecond || duration > 1600*time.Millisecond {
		t.Fatalf("duration is not command runtime: %v %v", duration, err)
	}
}

func TestProcessIdentityFailureCannotRunCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	bin := t.TempDir()
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mv"), []byte("#!/bin/sh\ncase \"$2\" in */pid) exit 1;; esac\nexec "+realMv+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "executed")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH")), dir, fmt.Sprintf("printf executed > %q", marker), "20", "64", "65")
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != launcherExit || !strings.Contains(string(raw), "unable to publish worker process identity") {
		t.Fatalf("expected definite pre-command PID publication failure: %q %v", raw, err)
	}
	if code := waitStatusFile(t, dir); code != launcherExit {
		t.Fatalf("pre-command publication failure exit: %d", code)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command executed despite missing published process identity: %v", err)
	}
}

func TestSupervisorIdentityPublicationFailureCannotRunCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	bin := t.TempDir()
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mv"), []byte("#!/bin/sh\ncase \"$2\" in */supervisor) exit 1;; esac\nexec "+realMv+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "executed")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := launchLocal(ctx, append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH")), dir, fmt.Sprintf("printf executed > %q", marker), "20", "64", "65")
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != launcherExit || !strings.Contains(string(raw), "unable to publish worker supervisor") {
		t.Fatalf("expected definite pre-command supervisor publication failure: %q %v", raw, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("command executed despite missing published supervisor identity: %v", err)
	}
}

func TestMissingStartMeasurementRemainsUnknown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "job")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Test a missing clock record with real output and exit status. Losing
	// the start measurement must not erase known output or invent elapsed time.
	raw, err := launchLocal(ctx, nil, dir, fmt.Sprintf("rm -f -- %q; printf fixture; exit 8", filepath.Join(dir, "started")), "20", "64", "65")
	if err != nil || strings.TrimSpace(string(raw)) != "done 8 -1" {
		t.Fatalf("missing clock measurement misreported: %q %v", raw, err)
	}
	duration, err := captureDuration("-1")
	if err != nil || duration != 0 {
		t.Fatalf("unknown duration converted into a measurement: %v %v", duration, err)
	}
}

// The supervisor may publish completed status immediately before disappearing.
// Force that exact interleaving at both the in-loop and final liveness probe
// without signaling any real process or relying on scheduler timing.
func TestLaunchPollChecksStatusAfterFailedLivenessProbe(t *testing.T) {
	for _, polls := range []string{"0", "1"} {
		t.Run("polls-"+polls, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{"supervisor": "12345\n", "pid": "12346 1\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// The fake shell builtin atomically publishes the very metadata
			// the supervisor writes, then reports the supervisor no longer alive.
			killRace := `kill() {
    : > "$dir/stdout.done"
    : > "$dir/stderr.done"
    printf '42\n' > "$dir/duration"
    printf '7\n' > "$dir/status.tmp"
    mv "$dir/status.tmp" "$dir/status"
    return 1
}
`
			raw, err := exec.Command("/bin/sh", "-c", killRace+launchCommand, "incident-launch", dir, polls).CombinedOutput()
			if err != nil || strings.TrimSpace(string(raw)) != "done 7 42" {
				t.Fatalf("completed status misclassified after liveness failed: %q %v", raw, err)
			}
			if err := os.Remove(filepath.Join(dir, "status")); err != nil {
				t.Fatal(err)
			}
			// Supervisor disappeared without publishing status: this is
			// still genuinely ambiguous, not a running or completed result.
			raw, err = exec.Command("/bin/sh", "-c", "kill() { return 1; }\n"+launchCommand, "incident-launch", dir, polls).CombinedOutput()
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != launcherExit || len(raw) != 0 {
				t.Fatalf("missing status incorrectly reported as valid metadata: %q %v", raw, err)
			}
		})
	}
}
