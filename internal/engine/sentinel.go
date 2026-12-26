package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Approval receives the requested command and its presentation. Prompt-mode
// approval is offered only if both are exactly equal.
type Approval func(ctx context.Context, original, display contract.Command) bool

// Sentinel decides whether the exact requested command may reach the terminal.
// It does not inspect, rewrite, classify, or execute the command.
type Sentinel struct {
	Mode    contract.SentinelMode
	Approve Approval
}

func (s Sentinel) Allow(ctx context.Context, command, display contract.Command) bool {
	if ctx.Err() != nil {
		return false
	}
	switch s.Mode {
	case "", contract.SentinelAuto:
		return true
	case contract.SentinelPrompt:
		return command == display && s.Approve != nil && s.Approve(ctx, command, display) && ctx.Err() == nil
	default:
		return false
	}
}

// CommandApproval presents the exact command on the local CLI, never via
// the model. A response authorizes only that displayed command for this call.
func CommandApproval(in io.Reader, out io.Writer) Approval {
	reader := bufio.NewReader(in)
	var mu sync.Mutex
	abandoned := false
	return func(ctx context.Context, original, display contract.Command) bool {
		// A generic caller-owned stream cannot be interrupted safely.
		// Never reuse this session after abandoning outstanding I/O, or
		// allow concurrent calls to compete for the same answer.
		if ctx.Err() != nil || !mu.TryLock() {
			return false
		}
		defer mu.Unlock()
		if abandoned {
			return false
		}
		type outcome struct{ approved, abandon bool }
		done := make(chan outcome, 1)
		go func() {
			if ctx.Err() != nil {
				done <- outcome{}
				return
			}
			if original != display {
				_, _ = io.WriteString(out, "Command denied: redaction prevents exact approval.\n")
				done <- outcome{}
				return
			}
			prompt := fmt.Sprintf("Run command in %q?\n%q\n[y/N] ", display.CWD, display.Shell)
			if n, err := io.WriteString(out, prompt); err != nil || n != len(prompt) || ctx.Err() != nil {
				// Do not read after a failed or canceled output write.
				done <- outcome{abandon: true}
				return
			}
			answer, err := reader.ReadString('\n')
			answer = strings.ToLower(strings.TrimSpace(answer))
			done <- outcome{approved: (err == nil || err == io.EOF) && (answer == "yes" || answer == "y"), abandon: err != nil && err != io.EOF}
		}()
		select {
		case result := <-done:
			if result.abandon || ctx.Err() != nil {
				abandoned = true
				return false
			}
			return result.approved
		case <-ctx.Done():
			abandoned = true
			return false
		}
	}
}
