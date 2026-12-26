package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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

// Run the child in the foreground so INT/QUIT keep their default disposition.
// Only readers run asynchronously. They drain excess bytes without exposing
// partial output. Measure runtime before waiting for descendants' pipes.
const superviseCommand = `set +m
mask=$(umask)
umask 077
dir=$1
shell=$2
cap=$4
limit=$5
fail() {
    printf '%s\n' "$1" > "$dir/launch.failed"
    exit 125
}
mkdir -m 700 -- "$dir" || exit 125
echo "$$" > "$dir/supervisor.tmp" && mv "$dir/supervisor.tmp" "$dir/supervisor" || fail 'unable to publish worker supervisor'
mkfifo "$dir/stdout.pipe" "$dir/stderr.pipe" || fail 'unable to create worker output pipes'
capture() {
    file=$1
    if command -v head >/dev/null; then
        head -c "$limit" > "$file.partial" || return 1
    else
        dd bs=1 count="$limit" > "$file.partial" 2>/dev/null || return 1
    fi
    cat >/dev/null || return 1
    if [ "$(wc -c < "$file.partial")" -eq "$limit" ]; then
        rm "$file.partial" && echo "output truncated at $cap bytes" > "$file.truncated" || return 1
    else
        mv "$file.partial" "$file" || return 1
    fi
    : > "$file.done"
}
for stream in stdout stderr; do
    file=$dir/$stream
    (capture "$file" || { cat >/dev/null; : > "$file.failed"; }) < "$file.pipe" &
done
group=0
if command -v setsid >/dev/null; then group=1; fi
runner='dir=$1
exec </dev/null >"$dir/stdout.pipe" 2>"$dir/stderr.pipe"
if ! (echo "$$ $4" > "$dir/pid.tmp" && mv "$dir/pid.tmp" "$dir/pid"); then
    echo "unable to publish worker process identity" > "$dir/launch.failed"
    exit 125
fi
read -r start rest < /proc/uptime && echo "$start" > "$dir/started"
umask "$5"
exec "$2" -c "$3"'
set -- "$shell" -c "$runner" incident-runner "$dir" "$shell" "$3" "$group" "$mask"
if [ "$group" = 1 ]; then set -- setsid "$@"; fi
"$@"
code=$?
duration=-1
if read -r end rest < /proc/uptime && read -r start < "$dir/started"; then
    case "$end:$start" in
        *[!0-9.:]*) ;;
        *.[0-9][0-9]:*.[0-9][0-9])
            duration=$(( (${end%.*}-${start%.*})*100 + 1${end#*.} - 1${start#*.} ));;
    esac
fi
echo "$duration" > "$dir/duration"
for i in 1 2 3 4 5; do
    [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] && break
    sleep 0.1
done
echo "$code" > "$dir/status.tmp" && mv "$dir/status.tmp" "$dir/status" || {
    echo 'unable to publish worker exit status' > "$dir/status.failed"
    exit 125
}`

const launchCommand = `dir=$1
i=${2:-0}
alive() { read -r supervisor < "$dir/supervisor" && kill -0 "$supervisor" 2>/dev/null; }
while [ "$i" -gt 0 ] && [ ! -f "$dir/status" ] && [ ! -f "$dir/launch.failed" ]; do
    if [ -f "$dir/supervisor" ]; then alive || break; fi
    sleep 0.1
    i=$((i-1))
done
running=false
[ -f "$dir/pid" ] && alive && running=true
if [ -f "$dir/launch.failed" ]; then
    echo failed
    cat "$dir/launch.failed" >&2
    exit 125
elif [ ! -d "$dir" ]; then echo missing
elif [ -f "$dir/status.failed" ]; then cat "$dir/status.failed" >&2; exit 125
elif [ -f "$dir/status" ]; then
    read -r code < "$dir/status" || exit 125
    read -r duration < "$dir/duration" || duration=-1
    state=pending
    [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] && state=done
    if [ -f "$dir/stdout.failed" ] || [ -f "$dir/stderr.failed" ]; then state=capture-failed; fi
    echo "$state $code $duration"
elif "$running"; then
    read -r pid group < "$dir/pid" || exit 125
    echo "running $pid $group"
else exit 125
fi`

const observeCommand = launchCommand
const completed = `dir=$1
[ -f "$dir/status" ] && [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] || exit 125
[ ! -f "$dir/stdout.failed" ] && [ ! -f "$dir/stderr.failed" ] || exit 125
`
const readCommandOutput = completed + `
if [ -f "$dir/stdout.truncated" ] || [ -f "$dir/stderr.truncated" ]; then exit 124; fi
for stream in stdout stderr; do
    [ -f "$dir/$stream" ] && [ ! -L "$dir/$stream" ] || exit 125
done
cat "$dir/stdout" && cat "$dir/stderr" >&2 || exit 125`
const releaseCommand = `[ -e "$1" ] || [ -L "$1" ] || exit 0
` + completed + `rm -rf -- "$dir" && [ ! -e "$dir" ] && [ ! -L "$dir" ]`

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
	r, ready, err := c.observe(ctx, dir, "incident-launch", "50")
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
	return c.observe(ctx, dir, "incident-observe", "0")
}
func (c *container) observe(ctx context.Context, dir, action, polls string) (contract.Result, bool, error) {
	r := contract.Result{ExitCode: -1}
	if !validJobDirectory(dir) {
		return r, false, errors.New("invalid worker job handle")
	}
	s := c.spec
	prefix := []string{"exec", "--workdir", s.Workspace, c.name, s.Shell, "-c"}
	m, err := docker(ctx, nil, contract.DefaultOutputBytes, append(prefix, launchCommand, action, dir, polls)...)
	if err != nil {
		return r, false, err
	}
	if m.ExitCode == launcherExit && !m.Truncated && strings.TrimSpace(m.Stdout) == "failed" {
		r.ExitCode = launcherExit
		return r, true, errors.New(m.Stderr)
	}
	if m.Truncated {
		return r, false, errors.New("worker diagnostic output truncated")
	}
	if m.ExitCode != 0 {
		return r, false, fmt.Errorf("unable to observe worker job (exit %d): %s", m.ExitCode, strings.TrimSpace(m.Stderr))
	}
	f := strings.Fields(m.Stdout)
	if len(f) == 1 && f[0] == "missing" {
		return r, false, errors.New("worker job directory missing")
	}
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
	if err != nil {
		return r, false, err
	}
	switch f[0] {
	case "pending":
		return r, false, nil
	case "capture-failed":
		return r, true, errors.New(captureFailedMessage)
	default:
		out, err := docker(ctx, nil, s.MaxOutputBytes, append(prefix, readCommandOutput, "incident-output", dir)...)
		if err != nil {
			return r, false, err
		}
		switch out.ExitCode {
		case 0:
			r.Stdout, r.Stderr, r.Truncated = out.Stdout, out.Stderr, out.Truncated
		case 124:
			r.Truncated = true
		default:
			return r, false, errors.New("unable to read worker command output")
		}
		return r, true, nil
	}
}

func (c *container) ReleaseJob(ctx context.Context, dir string) error {
	if !validJobDirectory(dir) {
		return errors.New("invalid worker job handle")
	}
	_, err := c.exec(ctx, c.spec.Workspace, c.spec.Shell, "-c", releaseCommand, "incident-release", dir)
	return err
}
