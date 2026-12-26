package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestSentinel(t *testing.T) {
	command := contract.Command{CWD: "/workspace", Shell: "apt-get update && apt-get install -y ed"}
	for _, tc := range []struct {
		mode                  contract.SentinelMode
		approve, want, called bool
	}{
		{contract.SentinelAuto, false, true, false},
		{contract.SentinelPrompt, true, true, true},
		{contract.SentinelPrompt, false, false, true},
		{"unknown", true, false, false},
	} {
		called := false
		s := Sentinel{Mode: tc.mode, Approve: func(_ context.Context, c, display contract.Command) bool {
			called = true
			if c != command || display != command {
				t.Fatalf("command modified: %+v", c)
			}
			return tc.approve
		}}
		if got := s.Allow(context.Background(), command, command); got != tc.want || called != tc.called {
			t.Fatalf("mode=%s allowed=%v called=%v", tc.mode, got, called)
		}
	}
}

func TestSentinelGateAtExecution(t *testing.T) {
	for _, approved := range []bool{true, false} {
		cmd := contract.Command{CWD: "/workspace", Shell: "apt-get update && apt-get install -y ed"}
		w := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
			if c != cmd {
				t.Fatalf("modified terminal input: %+v", c)
			}
			return contract.Result{Stdout: "ok"}, nil
		}}
		store := &fakeStore{}
		d := deps(w, store, modelFn(func(_ context.Context, i contract.Input) (contract.Decision, error) {
			if len(i.History) == 0 {
				return contract.Decision{Calls: []contract.CommandCall{{Command: cmd}}, Tokens: 1}, nil
			}
			if (i.History[0].Result.ExitCode == 0) != approved {
				t.Fatalf("unexpected result %+v", i.History[0])
			}
			return contract.Decision{Report: "Result [" + i.History[0].Result.EvidenceAlias + "]", Tokens: 1}, nil
		}))
		d.Sentinel = Sentinel{Mode: contract.SentinelPrompt, Approve: func(_ context.Context, c, display contract.Command) bool {
			if c != cmd || display != cmd {
				t.Fatal("wrong approval command")
			}
			return approved
		}}
		result, err := Run(context.Background(), d, baseSpec())
		if err != nil || result.Status != contract.StatusComplete {
			t.Fatalf("run %+v: %v", result, err)
		}
		if (w.calls == 1) != approved {
			t.Fatalf("executed %d times", w.calls)
		}
		decision := "denied"
		if approved {
			decision = "allowed"
		}
		found := false
		for _, ev := range store.events {
			if ev.Kind == contract.EventCommandApproval && ev.Message == decision {
				found = true
			}
		}
		if !found {
			t.Fatal("approval decision not audited")
		}
	}
}

func TestCommandApproval(t *testing.T) {
	command := contract.Command{CWD: "/workspace", Shell: "pwd"}
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{"y\n", true},
		{" YES \n", true},
		{"yes", true},
		{"n\n", false},
		{"\n", false},
		{"", false},
		{"maybe\n", false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var out bytes.Buffer
			s := Sentinel{Mode: contract.SentinelPrompt, Approve: CommandApproval(strings.NewReader(tc.input), &out)}
			if got := s.Allow(context.Background(), command, command); got != tc.want {
				t.Fatalf("allowed = %v, want %v", got, tc.want)
			}
			if !strings.Contains(out.String(), command.CWD) || !strings.Contains(out.String(), command.Shell) {
				t.Fatalf("prompt omitted command: %q", out.String())
			}
		})
	}
}

type promptWriter struct {
	short bool
}

func (w promptWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	return 0, errors.New("cannot display prompt")
}

func TestCommandApprovalDeniesUndisplayedPrompt(t *testing.T) {
	command := contract.Command{CWD: "/workspace", Shell: "pwd"}
	for _, tc := range []struct {
		name   string
		writer promptWriter
	}{
		{"write error", promptWriter{}},
		{"short write", promptWriter{short: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := bytes.NewBufferString("yes\n")
			if CommandApproval(input, tc.writer)(context.Background(), command, command) {
				t.Fatal("undisplayed prompt authorized command")
			}
			if input.String() != "yes\n" {
				t.Fatal("approval consumed despite undisplayed prompt")
			}
		})
	}
}

func TestApprovalDeniesRedactedExecutableSyntax(t *testing.T) {
	// Harmless marker hidden by a configured synthetic secret.
	const secret = "example-secret; printf marker"
	command := contract.Command{CWD: "/workspace", Shell: "printf '%s' " + secret}
	worker := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{Stdout: "marker"}, nil
	}}
	memory := &fakeStore{}
	dependencies := deps(worker, memory, modelFn(func(_ context.Context, input contract.Input) (contract.Decision, error) {
		if len(input.History) == 0 {
			return contract.Decision{Calls: []contract.CommandCall{{Command: command}}, Tokens: 1}, nil
		}
		result := input.History[0].Result
		if result.ExitCode != 126 || !strings.Contains(result.Stderr, "Permission denied") ||
			strings.Contains(input.History[0].Command.Shell, secret) {
			t.Fatalf("unsafe or undisclosed denial: %+v", input.History[0])
		}
		return contract.Decision{Report: "Denied", Tokens: 1}, nil
	}))
	spec := baseSpec()
	spec.Worker.Env = map[string]string{"AUTH": secret}
	approvalCalled := false
	dependencies.Sentinel = Sentinel{Mode: contract.SentinelPrompt, Approve: func(context.Context, contract.Command, contract.Command) bool {
		approvalCalled = true
		return true
	}}
	result, err := Run(context.Background(), dependencies, spec)
	if err != nil || result.Status != contract.StatusComplete || worker.calls != 0 || approvalCalled {
		t.Fatalf("redacted command not safely denied: %+v, %v; calls=%d approvalCalled=%v", result, err, worker.calls, approvalCalled)
	}
	assertNoPersistedSecrets(t, memory, secret)
	for _, event := range memory.events {
		if event.Kind == contract.EventCommandApproval && event.Message == "denied" {
			return
		}
	}
	t.Fatal("redacted command denial not audited")
}

func TestAutoSentinelRetainsExactCommandBehavior(t *testing.T) {
	original := contract.Command{CWD: "/workspace", Shell: "printf harmless-marker"}
	display := contract.Command{CWD: "/workspace", Shell: "[REDACTED]"}
	s := Sentinel{Mode: contract.SentinelAuto, Approve: func(context.Context, contract.Command, contract.Command) bool {
		t.Fatal("auto mode requested approval")
		return false
	}}
	if !s.Allow(context.Background(), original, display) {
		t.Fatal("auto mode changed its existing behavior")
	}
}

func TestCommandApprovalRejectsChangedPresentationWithoutConsumingInput(t *testing.T) {
	original := contract.Command{CWD: "/workspace", Shell: "printf hidden-marker"}
	display := contract.Command{CWD: "/workspace", Shell: "[REDACTED]"}
	input := bytes.NewBufferString("yes\n")
	var out bytes.Buffer
	approve := CommandApproval(input, &out)
	if approve(context.Background(), original, display) || input.String() != "yes\n" {
		t.Fatal("changed presentation was approved or consumed input")
	}
	if rendered := out.String(); strings.Contains(rendered, "hidden-marker") || !strings.Contains(rendered, "denied") {
		t.Fatalf("unsafe denial presentation: %q", rendered)
	}
	if !approve(context.Background(), original, original) {
		t.Fatal("exact subsequent command was not approved")
	}
}

func TestRunDeniesUndisplayedPrompt(t *testing.T) {
	worker := &fakeWorker{}
	memory := &fakeStore{}
	dependencies := deps(worker, memory, modelFn(func(_ context.Context, input contract.Input) (contract.Decision, error) {
		if len(input.History) == 0 {
			return contract.Decision{Calls: []contract.CommandCall{{Command: contract.Command{Shell: "pwd"}}}, Tokens: 1}, nil
		}
		if input.History[0].Result.ExitCode != 126 {
			t.Fatalf("expected denied command, got %+v", input.History[0].Result)
		}
		return contract.Decision{Report: "Denied", Tokens: 1}, nil
	}))
	dependencies.Sentinel = Sentinel{Mode: contract.SentinelPrompt, Approve: CommandApproval(strings.NewReader("yes\n"), promptWriter{})}
	result, err := Run(context.Background(), dependencies, baseSpec())
	if err != nil || result.Status != contract.StatusComplete || worker.calls != 0 {
		t.Fatalf("unexpected run %+v, %v; worker calls: %d", result, err, worker.calls)
	}
	for _, event := range memory.events {
		if event.Kind == contract.EventCommandApproval {
			if event.Message != "denied" {
				t.Fatalf("incorrect approval event %+v", event)
			}
			return
		}
	}
	t.Fatal("denial not recorded")
}

type blockingPromptWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingPromptWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

type observedApprovalReader struct {
	read chan struct{}
	once sync.Once
}

func (r *observedApprovalReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.read) })
	return copy(p, "yes\n"), nil
}

func TestCanceledBlockedPromptDoesNotDelayRunCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &blockingPromptWriter{started: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(out.release) }) }
	defer unblock()
	in := &observedApprovalReader{read: make(chan struct{})}
	approve := CommandApproval(in, out)
	w := &fakeWorker{}
	memory := &fakeStore{}
	d := deps(w, memory, modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
		return contract.Decision{Calls: []contract.CommandCall{{Command: contract.Command{Shell: "pwd"}}}, Tokens: 1}, nil
	}))
	d.Sentinel = Sentinel{Mode: contract.SentinelPrompt, Approve: approve}
	spec := baseSpec()
	spec.Timeout = 10 * time.Second
	type outcome struct {
		result contract.RunResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := Run(ctx, d, spec)
		done <- outcome{result, err}
	}()
	select {
	case <-out.started:
	case <-time.After(time.Second):
		t.Fatal("prompt write never entered")
	}
	cancel()
	select {
	case got := <-done:
		if got.err == nil || !got.result.Finalized || got.result.Status != contract.StatusIncomplete || w.closed != 1 || w.calls != 0 {
			t.Fatalf("run did not fail and clean up: %+v, calls=%d close=%d", got, w.calls, w.closed)
		}
	case <-time.After(time.Second):
		unblock()
		<-done
		t.Fatal("blocked prompt prevented cancellation cleanup")
	}
	unblock()
	// Cancellation must prevent an input read after the output returns.
	select {
	case <-in.read:
		t.Fatal("canceled prompt consumed a late answer")
	case <-time.After(50 * time.Millisecond):
	}
	command := contract.Command{CWD: "/workspace", Shell: "pwd"}
	if approve(context.Background(), command, command) {
		t.Fatal("abandoned approval session accepted a later command")
	}
}

type blockingApprovalReader struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingApprovalReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	<-r.release
	return copy(p, "yes\n"), nil
}

func TestCanceledBlockedApprovalReadCannotAuthorizeSubsequentCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := &blockingApprovalReader{started: make(chan struct{}), release: make(chan struct{})}
	defer close(in.release)
	var out bytes.Buffer
	approve := CommandApproval(in, &out)
	cmd := contract.Command{CWD: "/workspace", Shell: "pwd"}
	done := make(chan bool, 1)
	go func() { done <- approve(ctx, cmd, cmd) }()
	select {
	case <-in.started:
	case <-time.After(time.Second):
		t.Fatal("approval read never started")
	}
	cancel()
	select {
	case approved := <-done:
		if approved {
			t.Fatal("canceled read approved a command")
		}
	case <-time.After(time.Second):
		t.Fatal("approval could not cancel a blocked read")
	}
	// The reader belongs to the caller and may still be blocked. A new
	// request cannot safely share that pending read or treat its answer
	// as authorization for another command.
	next := make(chan bool, 1)
	go func() { next <- approve(context.Background(), cmd, cmd) }()
	select {
	case approved := <-next:
		if approved {
			t.Fatal("abandoned approval read authorized another command")
		}
	case <-time.After(time.Second):
		t.Fatal("abandoned session blocked a subsequent request")
	}
}

type failFirstPromptWriter struct {
	short bool
	calls int
}

func (w *failFirstPromptWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == 1 {
		if w.short {
			return len(p) - 1, nil
		}
		return 0, errors.New("prompt output failed")
	}
	return len(p), nil
}

func TestFailedPromptCannotAuthorizeLaterCommandWithQueuedAnswer(t *testing.T) {
	for _, short := range []bool{false, true} {
		input := bytes.NewBufferString("yes\n")
		writer := &failFirstPromptWriter{short: short}
		approve := CommandApproval(input, writer)
		first := contract.Command{Shell: "pwd"}
		second := contract.Command{Shell: "printf harmless-marker"}
		if approve(context.Background(), first, first) {
			t.Fatal("failed prompt was approved")
		}
		if approve(context.Background(), second, second) || writer.calls != 1 || input.String() != "yes\n" {
			t.Fatal("failed prompt left session reusable with a queued answer")
		}
	}
}

type failFirstApprovalReader struct{ calls int }

func (r *failFirstApprovalReader) Read(p []byte) (int, error) {
	r.calls++
	if r.calls == 1 {
		return copy(p, "y"), errors.New("approval input failed")
	}
	return copy(p, "yes\n"), nil
}

func TestFailedApprovalReadCannotAuthorizeLaterCommand(t *testing.T) {
	input := &failFirstApprovalReader{}
	var output bytes.Buffer
	approve := CommandApproval(input, &output)
	first := contract.Command{Shell: "pwd"}
	second := contract.Command{Shell: "printf harmless-marker"}
	if approve(context.Background(), first, first) {
		t.Fatal("failed read was approved")
	}
	if approve(context.Background(), second, second) || input.calls != 1 || strings.Contains(output.String(), second.Shell) {
		t.Fatal("failed read left session reusable with a queued answer")
	}
}

func TestExplicitDenialAllowsSubsequentExactApproval(t *testing.T) {
	var output bytes.Buffer
	approve := CommandApproval(strings.NewReader("no\nyes\n"), &output)
	first := contract.Command{Shell: "pwd"}
	second := contract.Command{Shell: "printf harmless-marker"}
	if approve(context.Background(), first, first) || !approve(context.Background(), second, second) {
		t.Fatal("explicit denial incorrectly abandoned session or approved command")
	}
}
