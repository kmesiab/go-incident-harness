package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
)

type Approval func(context.Context, c.Command, c.Command) bool
type Sentinel struct {
	Mode    c.SentinelMode
	Approve Approval
}

func (s Sentinel) Allow(ctx context.Context, cmd, display c.Command) bool {
	if ctx.Err() != nil {
		return false
	}
	if s.Mode == c.SentinelPrompt {
		return cmd == display && s.Approve != nil && s.Approve(ctx, cmd, display) && ctx.Err() == nil
	}
	return s.Mode == "" || s.Mode == c.SentinelAuto
}

// Caller-owned streams cannot be interrupted. Never reuse the session after
// cancelation or a failed read/write: a queued reply might authorize a new command.
func CommandApproval(in io.Reader, out io.Writer) Approval {
	reader := bufio.NewReader(in)
	var busy atomic.Bool
	return func(ctx context.Context, cmd, display c.Command) bool {
		if ctx.Err() != nil || !busy.CompareAndSwap(false, true) {
			return false
		}
		done := make(chan bool, 1)
		go func() {
			defer close(done)
			if cmd != display {
				io.WriteString(out, "Command denied: redaction prevents exact approval.\n")
				done <- false
				return
			}
			prompt := fmt.Sprintf("Run command in %q?\n%q\n[y/N] ", cmd.CWD, cmd.Shell)
			if n, e := io.WriteString(out, prompt); e != nil || n != len(prompt) || ctx.Err() != nil {
				return
			}
			answer, e := reader.ReadString('\n')
			if e == nil || e == io.EOF {
				answer = strings.ToLower(strings.TrimSpace(answer))
				done <- answer == "y" || answer == "yes"
			}
		}()
		select {
		case allowed, ok := <-done:
			busy.Store(!ok || ctx.Err() != nil)
			return allowed && ctx.Err() == nil
		case <-ctx.Done():
			return false
		}
	}
}
