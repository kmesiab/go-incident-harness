package worker

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const dockerCLI = "docker"

// Each stream is independently bounded during collection; returned combined output is also bounded.
// Write always acknowledges the entire input to let the process finish naturally.
type bounded struct {
	data      []byte
	max       int
	truncated bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.max - len(b.data)
	if remaining < 0 {
		remaining = 0
	}
	if len(p) > remaining {
		b.truncated = true
		p = p[:remaining]
	}
	b.data = append(b.data, p...)
	return n, nil
}

var _ io.Writer = (*bounded)(nil)

func docker(ctx context.Context, limit int, args ...string) (contract.Result, error) {
	return dockerInput(ctx, limit, nil, args...)
}
func dockerInput(ctx context.Context, limit int, input io.Reader, args ...string) (contract.Result, error) {
	return dockerInputMode(ctx, limit, input, false, args...)
}

// Terminal captures must reach redaction as two intact, individually bounded streams.
func dockerInputMode(ctx context.Context, limit int, input io.Reader, independentStreams bool, args ...string) (contract.Result, error) {
	start := time.Now()
	out, errout := &bounded{max: limit}, &bounded{max: limit}
	cmd := exec.CommandContext(ctx, dockerCLI, args...)
	cmd.Stdin = input
	cmd.Stdout = out
	cmd.Stderr = errout
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if remaining := limit - len(out.data); !independentStreams && len(errout.data) > remaining {
		errout.data = errout.data[:remaining]
		errout.truncated = true
	}
	result := contract.Result{Stdout: string(out.data), Stderr: string(errout.data), Duration: time.Since(start), Truncated: out.truncated || errout.truncated}
	if err == nil {
		return result, nil
	}
	result.ExitCode = -1
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		result.ExitCode = ee.ExitCode()
		return result, nil
	}
	return result, err
}
