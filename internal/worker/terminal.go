package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// This is an observation window, not a command timeout. A command that is
// still running can use the full remaining investigation lifetime. A short
// poll interval avoids adding a full second to ordinary terminal commands.
const foregroundPollCount = 50

const (
	jobDirectoryPrefix   = "/tmp/.incident-command-"
	jobDone              = "done"
	jobPending           = "pending"
	jobRunning           = "running"
	jobFailed            = "failed"
	jobCaptureFailed     = "capture-failed"
	captureFailedMessage = "worker output capture failed; output unavailable"
	jobMissing           = "missing"
	outputTruncatedExit  = 124
	launcherExit         = 125
)

// Detached Docker exec starts the supervisor as a foreground shell, with
// default signal dispositions. It starts capture readers asynchronously but
// executes the requested command synchronously, so POSIX asynchronous-list
// rules do not cause the command to inherit ignored INT/QUIT. The supervisor
// remains outside the command's session; neither its output nor its process
// lifetime is tied to the host Docker client.
const superviseCommand = `set +m
command_umask=$(umask)
umask 077
dir=$1
shell=$2
command=$3
limit=$4
capture_limit=$5
# The fixed failure marker is only for setup before executing the command.
fail() {
    printf '%s\n' "$1" > "$dir/launch.failed"
    exit 125
}
mkdir -m 700 -- "$dir" || exit 125
printf '%s\n' "$$" > "$dir/supervisor.tmp" && mv "$dir/supervisor.tmp" "$dir/supervisor" || fail 'unable to publish worker supervisor'
: > "$dir/stdout.partial" || fail 'unable to create worker stdout file'
: > "$dir/stderr.partial" || fail 'unable to create worker stderr file'
mkfifo -m 600 -- "$dir/stdout.pipe" "$dir/stderr.pipe" || fail 'unable to create worker output pipes'
capture() {
    file=$1
    capture_ok=1
    if command -v head >/dev/null 2>&1; then
        head -c "$capture_limit" > "$file.partial" || capture_ok=0
    else
        dd bs=1 count="$capture_limit" > "$file.partial" 2>/dev/null || capture_ok=0
    fi
    if [ "$(wc -c < "$file.partial")" -eq "$capture_limit" ]; then
        printf 'output truncated at %s bytes\n' "$limit" > "$file.truncated" || capture_ok=0
    fi
    cat > /dev/null || capture_ok=0
    if [ -f "$file.truncated" ]; then
        rm -f "$file.partial" || capture_ok=0
    elif [ "$capture_ok" -eq 1 ]; then
        mv "$file.partial" "$file" || capture_ok=0
    fi
    if [ "$capture_ok" -eq 1 ]; then
        : > "$file.done"
    else
        rm -f "$file.partial"
        : > "$file.failed"
    fi
}
# Linux /proc/uptime provides monotonic centiseconds on both GNU and BusyBox.
# The wrapper runs as a foreground child, publishes its actual PID before
# exec, and samples start immediately before entering the configured shell.
runner='dir=$1
shell=$2
command=$3
group=$4
command_umask=$5
# Redirect inside the child, not on the supervisor foreground invocation;
# shell-generated signal diagnostics belong to the supervisor, not evidence.
exec </dev/null >"$dir/stdout.pipe" 2>"$dir/stderr.pipe"
if ! printf "%s %s\n" "$$" "$group" > "$dir/pid.tmp" || ! mv "$dir/pid.tmp" "$dir/pid"; then
    printf "unable to publish worker process identity\n" > "$dir/launch.failed"
    exit 125
fi
if read -r ticks unused < /proc/uptime; then printf "%s\n" "$ticks" > "$dir/started"; fi
umask "$command_umask"
exec "$shell" -c "$command"'
capture "$dir/stdout" < "$dir/stdout.pipe" &
capture "$dir/stderr" < "$dir/stderr.pipe" &
if command -v setsid >/dev/null 2>&1; then
    setsid "$shell" -c "$runner" incident-runner "$dir" "$shell" "$command" 1 "$command_umask"
else
    "$shell" -c "$runner" incident-runner "$dir" "$shell" "$command" 0 "$command_umask"
fi
code=$?
# Take end time before waiting for background descendants to close their pipes.
# Duration remains unknown if the kernel clock or the start record is missing.
duration=-1
if read -r end unused < /proc/uptime && read -r started < "$dir/started"; then
    case "$end:$started" in
        *[!0-9.:]*) ;;
        *.[0-9][0-9]:*.[0-9][0-9])
            end_cs=$((${end%.*}*100 + 1${end#*.} - 100))
            start_cs=$((${started%.*}*100 + 1${started#*.} - 100))
            if [ "$end_cs" -ge "$start_cs" ]; then duration=$((end_cs-start_cs)); fi
            ;;
    esac
fi
printf '%s\n' "$duration" > "$dir/duration" || :
flush=0
while [ "$flush" -lt 5 ] && { { [ ! -f "$dir/stdout.done" ] && [ ! -f "$dir/stdout.failed" ]; } || { [ ! -f "$dir/stderr.done" ] && [ ! -f "$dir/stderr.failed" ]; }; }; do
    sleep 0.1
    flush=$((flush + 1))
done
if ! printf '%s\n' "$code" > "$dir/status.tmp" ||
   ! mv "$dir/status.tmp" "$dir/status" || [ ! -f "$dir/status" ]; then
    printf 'unable to publish worker exit status\n' > "$dir/status.failed"
    exit 125
fi`

// Both initial and later observations use the same exit metadata format.
const exitedMetadata = `    read -r code < "$dir/status" || exit 125
    duration=-1
    if [ -f "$dir/duration" ]; then read -r duration < "$dir/duration" || duration=-1; fi
    if [ -f "$dir/stdout.failed" ] || [ -f "$dir/stderr.failed" ]; then
        printf 'capture-failed %s %s\n' "$code" "$duration"
    elif [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ]; then
        printf 'done %s %s\n' "$code" "$duration"
    else
        printf 'pending %s %s\n' "$code" "$duration"
    fi`

// Poll a separately launched supervisor for the initial observation. A missing
// directory during startup is not a definite launch failure. A fixed failure
// marker is recoverable only when it explicitly originated before command exec.
const launchCommand = `dir=$1
polls=$2
fail() {
    printf 'failed\n'
    printf '%s\n' "$1" >&2
    exit 125
}
i=0
while [ "$i" -lt "$polls" ]; do
    if [ -f "$dir/status" ] || [ -f "$dir/status.failed" ] || [ -f "$dir/launch.failed" ]; then break; fi
    if [ -f "$dir/supervisor" ]; then
        read -r supervisor < "$dir/supervisor" || break
        kill -0 "$supervisor" 2>/dev/null || break
    fi
    sleep 0.1
    i=$((i + 1))
done
# A supervisor may publish status and exit during the final liveness
# check. Read terminal markers after the check, regardless of its result.
running=false
if [ ! -f "$dir/status" ] && [ -f "$dir/pid" ]; then
    if read -r supervisor < "$dir/supervisor" && kill -0 "$supervisor" 2>/dev/null; then
        running=true
    fi
fi
if [ -f "$dir/launch.failed" ]; then
    read -r reason < "$dir/launch.failed" || exit 125
    fail "$reason"
fi
[ ! -f "$dir/status.failed" ] || exit 125
if [ -f "$dir/status" ]; then
` + exitedMetadata + `
elif [ "$running" = true ]; then
    read -r pid group < "$dir/pid" || exit 125
    printf 'running %s %s\n' "$pid" "$group"
else
    exit 125
fi`

// Read only finalized captures. Use a transport exit marker for truncation,
// distinct from the foreground exit code already recorded by the supervisor.
// Raw truncated captures are not transferred to the host.
const readCommandOutput = `dir=$1
limit=$2
[ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] || exit 125
[ ! -f "$dir/stdout.failed" ] && [ ! -f "$dir/stderr.failed" ] || exit 125
if [ -f "$dir/stdout.truncated" ] || [ -f "$dir/stderr.truncated" ]; then
    exit 124
fi
[ -f "$dir/stdout" ] && [ ! -L "$dir/stdout" ] && [ -f "$dir/stderr" ] && [ ! -L "$dir/stderr" ] || exit 125
read_capture() {
    if command -v head >/dev/null 2>&1; then
        head -c "$limit" "$1"
    else
        dd bs=1 count="$limit" < "$1" 2>/dev/null
    fi
}
read_capture "$dir/stdout" || exit 125
read_capture "$dir/stderr" >&2 || exit 125`

func (c *container) startSupervisor(ctx context.Context, dir, command, limit string) (contract.Result, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return contract.Result{}, errors.New("worker closed")
	}
	return docker(ctx, contract.DefaultOutputBytes, "exec", "--detach", "--workdir", c.spec.Workspace, c.name,
		c.spec.Shell, "-c", superviseCommand, "incident-supervise", dir, c.spec.Shell, command, strconv.Itoa(c.spec.MaxOutputBytes), limit)
}

// Duration is measured by the supervisor, never by a host polling window.
func captureDuration(value string) (time.Duration, error) {
	ticks, err := strconv.ParseInt(value, 10, 64)
	if err != nil || ticks < -1 || ticks > int64(1<<63-1)/int64(10*time.Millisecond) {
		return 0, errors.New("invalid worker command duration")
	}
	if ticks == -1 {
		return 0, nil
	}
	return time.Duration(ticks) * 10 * time.Millisecond, nil
}

func (c *container) execCommand(ctx context.Context, command string) (contract.Result, error) {
	if err := ctx.Err(); err != nil {
		return contract.Result{}, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return contract.Result{}, err
	}
	dir := jobDirectoryPrefix + hex.EncodeToString(id[:])
	// The directory is a candidate until trustworthy launcher metadata
	// establishes an issued handle. Retain it on ambiguous launch outcomes.
	unknown := contract.Result{ExitCode: -1, JobDirectory: dir}
	// Avoid overflow if a caller constructed an unusually large limit.
	limit := strconv.FormatUint(uint64(c.spec.MaxOutputBytes)+1, 10)
	meta, err := c.startSupervisor(ctx, dir, command, limit)
	if err != nil {
		// Local argv/process-start rejection cannot have created the capture.
		// A failed transport after process start is ambiguous: retain the
		// candidate directory and let teardown observe it, including absence.
		var pathErr *os.PathError
		var execErr *exec.Error
		if errors.As(err, &pathErr) || errors.As(err, &execErr) || errors.Is(err, syscall.E2BIG) {
			return meta, err
		}
		return unknown, err
	}
	if meta.ExitCode != 0 || meta.Truncated {
		return unknown, fmt.Errorf("unable to start worker command (exit %d)", meta.ExitCode)
	}
	meta, err = c.execArgsLimit(ctx, contract.DefaultOutputBytes, c.spec.Workspace, c.spec.Shell, "-c", launchCommand, "incident-launch", dir, strconv.Itoa(foregroundPollCount))
	if err != nil {
		return unknown, err
	}
	if meta.ExitCode == launcherExit && !meta.Truncated && strings.TrimSpace(meta.Stdout) == jobFailed {
		// The fixed launcher marker distinguishes a local terminal failure
		// from a Docker transport error with the same exit code.
		meta.Stdout = ""
		meta.Duration = 0
		return meta, nil
	}
	if meta.ExitCode != 0 || meta.Truncated {
		return unknown, fmt.Errorf("unable to start worker command (exit %d)", meta.ExitCode)
	}
	fields := strings.Fields(meta.Stdout)
	if len(fields) == 3 && fields[0] == jobRunning {
		pid, err := strconv.Atoi(fields[1])
		if err != nil || pid <= 1 || (fields[2] != "0" && fields[2] != "1") {
			return unknown, errors.New("invalid worker command process identity")
		}
		return contract.Result{
			ExitCode: -1, Running: true,
			JobDirectory: dir, PID: pid, ProcessGroup: fields[2] == "1",
		}, nil
	}
	result, complete, err := c.readExitedJob(ctx, dir, fields)
	if complete && err != nil {
		// A definitive capture failure is an ordinary, unavailable-output
		// terminal result; the container owner cleans up the failed capture.
		result.Stderr = err.Error()
		return result, nil
	}
	if complete {
		result.CompletedCapture = dir
	} else {
		result.JobDirectory = dir
		if err == nil {
			result.Stderr = "output capture incomplete; read published files after both .done markers appear"
		}
	}
	return result, err
}

// observeCommand reads only supervisor metadata, not an open output stream.
const observeCommand = `dir=$1
if [ ! -d "$dir" ]; then
    printf 'missing\n'
elif [ -f "$dir/status.failed" ]; then
    printf 'failed\n'
elif [ -f "$dir/status" ]; then
` + exitedMetadata + `
else
    printf 'running\n'
fi`

func validJobDirectory(dir string) bool {
	suffix, ok := strings.CutPrefix(dir, jobDirectoryPrefix)
	if !ok || len(suffix) != 32 {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

// ObserveJob reads only an issued terminal handle. It never starts a model
// command, waits for a process, or deletes the captured evidence.
func (c *container) ObserveJob(ctx context.Context, dir string) (contract.Result, bool, error) {
	unknown := contract.Result{ExitCode: -1}
	if !validJobDirectory(dir) {
		return unknown, false, errors.New("invalid worker job handle")
	}
	meta, err := c.execArgsLimit(ctx, contract.DefaultOutputBytes, c.spec.Workspace, c.spec.Shell, "-c", observeCommand, "incident-observe", dir)
	if err != nil {
		return unknown, false, fmt.Errorf("unable to observe worker job: %w", err)
	}
	if meta.Truncated {
		return unknown, false, errors.New("unable to observe worker job: diagnostic output truncated")
	}
	if meta.ExitCode != 0 {
		message := fmt.Sprintf("unable to observe worker job (exit %d)", meta.ExitCode)
		if diagnostic := strings.TrimSpace(meta.Stderr); diagnostic != "" {
			message += ": " + diagnostic
		}
		return unknown, false, errors.New(message)
	}
	fields := strings.Fields(meta.Stdout)
	if len(fields) == 1 {
		switch fields[0] {
		case jobMissing:
			return unknown, false, errors.New("worker job directory missing")
		case jobFailed:
			return unknown, false, errors.New("worker job status publication failed")
		case jobRunning:
			return unknown, false, nil
		}
	}
	return c.readExitedJob(ctx, dir, fields)
}

// readExitedJob is the single parser for initial and later exit observations.
// Only a definitive capture failure returns a completed observation with error.
func (c *container) readExitedJob(ctx context.Context, dir string, fields []string) (contract.Result, bool, error) {
	unknown := contract.Result{ExitCode: -1}
	if len(fields) != 3 || (fields[0] != jobDone && fields[0] != jobPending && fields[0] != jobCaptureFailed) {
		return unknown, false, errors.New("invalid worker job observation")
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 0 || code > 255 {
		return unknown, false, errors.New("invalid worker job exit status")
	}
	duration, err := captureDuration(fields[2])
	if err != nil {
		return contract.Result{ExitCode: code}, false, err
	}
	if fields[0] == jobPending {
		return contract.Result{ExitCode: code, Duration: duration}, false, nil
	}
	if fields[0] == jobCaptureFailed {
		return contract.Result{ExitCode: code, Duration: duration}, true, errors.New(captureFailedMessage)
	}
	limit := strconv.FormatUint(uint64(c.spec.MaxOutputBytes)+1, 10)
	result, err := c.readJob(ctx, dir, code, limit)
	result.Duration = duration
	return result, err == nil, err
}

func (c *container) readJob(ctx context.Context, dir string, code int, limit string) (contract.Result, error) {
	result, err := c.execArgsMode(ctx, c.spec.MaxOutputBytes, true, c.spec.Workspace, c.spec.Shell, "-c", readCommandOutput, "incident-output", dir, limit)
	if err != nil {
		return contract.Result{ExitCode: code}, err
	}
	if result.ExitCode == outputTruncatedExit {
		return contract.Result{ExitCode: code, Truncated: true}, nil
	}
	if result.ExitCode != 0 {
		return contract.Result{ExitCode: code}, errors.New("unable to read worker command output")
	}
	result.ExitCode = code
	return result, nil
}

// ReleaseJob deletes only a completed, issued capture directory. The engine
// calls it after publishing the redacted observation to its durable store.
const releaseCommand = `dir=$1
[ -e "$dir" ] || [ -L "$dir" ] || exit 0
[ -f "$dir/status" ] && [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] || exit 125
[ ! -f "$dir/stdout.failed" ] && [ ! -f "$dir/stderr.failed" ] || exit 125
rm -rf -- "$dir" || exit 125
[ ! -e "$dir" ] && [ ! -L "$dir" ]`

func (c *container) ReleaseJob(ctx context.Context, dir string) error {
	if !validJobDirectory(dir) {
		return errors.New("invalid worker job handle")
	}
	result, err := c.execArgsLimit(ctx, contract.DefaultOutputBytes, c.spec.Workspace, c.spec.Shell, "-c", releaseCommand, "incident-release", dir)
	if err != nil || result.ExitCode != 0 || result.Truncated {
		return errors.New("unable to release worker job capture")
	}
	return nil
}

var _ contract.JobCollector = (*container)(nil)

func (c *container) Exec(ctx context.Context, cmd contract.Command) (contract.Result, error) {
	// The model supplies shell text, not a working directory. Shell syntax
	// (including cd) is interpreted only by the worker shell.
	if strings.ContainsRune(cmd.Shell, 0) {
		return contract.Result{ExitCode: 126, Stderr: "cannot execute command containing a NUL byte"}, nil
	}
	result, err := c.execCommand(ctx, cmd.Shell)
	if errors.Is(err, syscall.E2BIG) {
		// The kernel rejected the argv, not the model protocol. Report like
		// a terminal error so the investigator can retry a smaller command.
		result.ExitCode = 126
		result.Stderr = "argument list too long"
		return result, nil
	}
	return result, err
}
