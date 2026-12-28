package worker

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const (
	jobDirectoryPrefix   = "/tmp/.incident-command-"
	captureFailedMessage = "worker output capture failed; output unavailable"
	launcherExit         = 125
	jobRunning           = "running"
	jobDone              = "done"
)

//go:embed supervise.sh
var superviseCommand string

//go:embed observe.sh
var observeCommand string

const releaseCommand = `[ -e "$1" ] || [ -L "$1" ] || exit 0
dir=$1
[ -f "$dir/status" ] && [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] || exit 125
[ ! -f "$dir/stdout.failed" ] && [ ! -f "$dir/stderr.failed" ] || exit 125
rm -rf -- "$dir" && [ ! -e "$dir" ] && [ ! -L "$dir" ]`

var validJobDirectory = regexp.MustCompile(`^/tmp/\.incident-command-[a-f0-9]{32}$`).MatchString

func captureDuration(value string) (time.Duration, error) {
	if value == "-1" {
		return 0, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 || n > int64(1<<63-1)/int64(10*time.Millisecond) {
		return 0, errors.New("invalid worker duration")
	}
	return time.Duration(n) * 10 * time.Millisecond, nil
}

func (c *container) Exec(ctx context.Context, cmd contract.Command) (contract.Result, error) {
	if strings.ContainsRune(cmd.Shell, 0) {
		return contract.Result{ExitCode: 126, Stderr: "cannot execute command containing a NUL byte"}, nil
	}
	if c.closed.Load() {
		return contract.Result{}, errors.New("worker closed")
	}
	var id [16]byte
	rand.Read(id[:])
	dir := fmt.Sprintf("%s%x", jobDirectoryPrefix, id)
	s := c.spec
	_, err := checked(ctx, nil, "exec", "--detach", "--workdir", s.Workspace, c.name, s.Shell, "-c", superviseCommand,
		"incident-supervise", dir, s.Shell, cmd.Shell, strconv.Itoa(s.MaxOutputBytes), strconv.FormatUint(uint64(s.MaxOutputBytes)+1, 10))
	if errors.Is(err, syscall.E2BIG) {
		return contract.Result{ExitCode: 126, Stderr: "argument list too long"}, nil
	}
	if err != nil {
		return contract.Result{ExitCode: -1, JobDirectory: dir}, err
	}
	r, ready, err := c.observe(ctx, dir, "incident-launch")
	switch {
	case !ready:
		r.JobDirectory = dir
		if err == nil && !r.Running {
			r.Stderr = "output capture incomplete; read published files after both .done markers appear"
		}
	case err != nil:
		r.Stderr, err = err.Error(), nil
	default:
		r.CompletedCapture = dir
	}
	return r, err
}

func (c *container) ObserveJob(ctx context.Context, dir string) (contract.Result, bool, error) {
	return c.observe(ctx, dir, "incident-observe")
}
func (c *container) observe(ctx context.Context, dir, action string) (contract.Result, bool, error) {
	r := contract.Result{ExitCode: -1}
	if !validJobDirectory(dir) {
		return r, false, errors.New("invalid worker job handle")
	}
	s := c.spec
	// Leave room for the status line, even with a very small output limit.
	const headerLimit = 128
	limit := min(s.MaxOutputBytes, math.MaxInt-headerLimit) + headerLimit
	m, err := docker(ctx, nil, limit, "exec", "--workdir", s.Workspace, c.name, s.Shell, "-c", observeCommand, action, dir)
	if err != nil {
		return r, false, err
	}
	if m.Truncated {
		return r, false, errors.New("worker diagnostic output truncated")
	}
	if m.ExitCode == launcherExit && strings.TrimSpace(m.Stdout) == "failed" {
		r.ExitCode = launcherExit
		return r, true, errors.New(m.Stderr)
	}
	if m.ExitCode != 0 && m.ExitCode != 124 {
		if strings.HasPrefix(m.Stdout, "done ") {
			return r, false, errors.New(captureFailedMessage)
		}
		return r, false, fmt.Errorf("unable to observe worker job (exit %d): %s", m.ExitCode, strings.TrimSpace(m.Stderr))
	}
	end := strings.IndexByte(m.Stdout[:min(len(m.Stdout), headerLimit)], '\n')
	if end < 0 {
		return r, false, errors.New("missing worker job header")
	}
	f, stdout := strings.Fields(m.Stdout[:end]), m.Stdout[end+1:]
	if len(f) != 3 {
		return r, false, errors.New("invalid worker job metadata")
	}
	n, err := strconv.Atoi(f[1])
	if f[0] == jobRunning && err == nil && n > 1 && (f[2] == "1" || f[2] == "0") {
		r.PID, r.ProcessGroup, r.Running = n, f[2] == "1", true
		return r, false, nil
	}
	if err != nil || n < 0 || n > 255 || (f[0] != jobDone && f[0] != "pending" && f[0] != "capture-failed") {
		return r, false, errors.New("invalid worker exit code")
	}
	r.ExitCode = n
	r.Duration, err = captureDuration(f[2])
	if err != nil || f[0] == "pending" {
		return r, false, err
	}
	if f[0] == "capture-failed" {
		return r, true, errors.New(captureFailedMessage)
	}
	r.Truncated = m.ExitCode == 124 || len(stdout) > s.MaxOutputBytes || len(m.Stderr) > s.MaxOutputBytes
	if !r.Truncated {
		r.Stdout, r.Stderr = stdout, m.Stderr
	}
	return r, true, nil
}

func (c *container) ReleaseJob(ctx context.Context, dir string) error {
	if !validJobDirectory(dir) {
		return errors.New("invalid worker job handle")
	}
	_, err := c.exec(ctx, c.spec.Workspace, c.spec.Shell, "-c", releaseCommand, "incident-release", dir)
	return err
}
