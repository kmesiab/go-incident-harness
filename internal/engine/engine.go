// Package engine owns one investigation. The model owns the strategy.
package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
)

const maxDiagnosticBytes = 64 << 10

type Dependencies struct {
	Model       c.Model
	Environment c.Environment
	Store       c.Store
	Sentinel    Sentinel
	OnStarted   func(runID string) error
}

type Spec struct {
	Worker        c.WorkerSpec
	Instructions  string
	Task          string
	Timeout       time.Duration
	MaxIterations int
	MaxTokens     int
	Secrets       []string
	Metadata      *c.RunMetadata
}

type run struct {
	Dependencies
	spec Spec
	redactor
	out             c.RunResult
	input           c.Input
	worker          c.Worker
	jobs            []*job
	sequence        int
	uncertain       bool
	requestFailures []string
}

func Run(parent context.Context, deps Dependencies, s Spec) (out c.RunResult, err error) {
	w := s.Worker
	switch {
	case deps.Model == nil || deps.Environment == nil || deps.Store == nil || deps.Sentinel.Mode.Validate() != nil ||
		strings.TrimSpace(s.Task) == "" || strings.TrimSpace(s.Instructions) == "" || w.MaxOutputBytes <= 0:
		return out, errors.New("invalid investigation configuration")
	case s.Timeout <= 0 || s.MaxIterations <= 0 || s.MaxTokens < 0:
		return out, errors.New("positive time and iteration limits and a nonnegative optional token limit required")
	}
	r := run{Dependencies: deps, spec: s, redactor: newRedactor(s.Secrets, w.Env, w.PublicEnvKeys)}
	fields := []string{w.Image, w.Workspace, w.Shell, w.Network, w.User}
	for k, v := range w.Env {
		fields = append(fields, k, v)
	}
	for _, repo := range w.Repositories {
		fields = append(fields, repo.Name, repo.URL, repo.Description, repo.Revision)
	}
	if slices.ContainsFunc(slices.Concat(fields, w.Tools, w.Packages), r.hostSecret) {
		return out, errors.New("worker configuration contains a host-only secret")
	}
	ctx, cancel := context.WithTimeout(parent, s.Timeout)
	defer cancel()
	var id [16]byte
	rand.Read(id[:])
	w.RunID = fmt.Sprintf("%x", id)
	r.out = c.RunResult{RunID: w.RunID, Status: c.StatusIncomplete, Cost: "0", StartedAt: time.Now().UTC()}
	r.input = c.Input{RunID: w.RunID, RequireUsage: s.MaxTokens > 0, Task: r.text(s.Task), Instructions: r.text(s.Instructions)}
	if err := r.emit(ctx, &c.Event{Kind: c.EventStarted, Task: r.input.Task, Metadata: r.metadata(s.Metadata)}); err != nil {
		if r.uncertain {
			return out, fmt.Errorf("started event append outcome uncertain (run_id=%s): %s", w.RunID, r.text(err.Error()))
		}
		return out, errors.New(r.text(err.Error()))
	}
	defer func() {
		fail := func(label string, e error) {
			if e != nil {
				msg := label + ": " + r.text(e.Error())
				r.out.Status = c.StatusIncomplete
				r.out.Report += "\n" + msg
				err = errors.Join(err, errors.New(msg))
			}
		}
		if r.worker != nil {
			audit, stop := context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
			observe, end := context.WithTimeout(audit, 15*time.Second)
			fail("job observation audit failed", r.collect(observe, audit, true))
			end()
			stop()
			fail("worker cleanup failed", r.worker.Close())
		}
		for _, msg := range r.requestFailures {
			if r.out.Report != "" {
				r.out.Report += "\n"
			}
			r.out.Report += msg
		}
		if r.out.Unmetered > 0 {
			r.out.Report += fmt.Sprintf("\n\nToken count incomplete. Requests without confirmed usage: %d.", r.out.Unmetered)
		}
		r.out.FinishedAt = time.Now().UTC()
		finish, done := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
		defer done()
		e := deps.Store.Finish(finish, r.out)
		fail("final record persistence failed", e)
		r.out.Finalized = e == nil
		out = r.out
	}()
	if err = r.investigate(ctx, w); err != nil {
		err = errors.New(r.text(err.Error()))
		r.out.Report = "Investigation incomplete: " + err.Error()
	}
	return r.out, err
}

func (r *run) hostSecret(value string) bool {
	return slices.ContainsFunc(r.spec.Secrets, func(key string) bool { return c.ContainsHostSecret(value, key) })
}

// Never retry a write whose commit outcome is unknown.
func (r *run) emit(ctx context.Context, e *c.Event) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	e.RunID, e.Sequence, e.At = r.out.RunID, r.sequence+1, time.Now().UTC()
	if e.Result != nil {
		e.Result.EvidenceID = fmt.Sprintf("%s-%06d", e.RunID, e.Sequence)
		r.cleanResult(e.Result, r.spec.Worker.MaxOutputBytes)
	}
	if err := r.Store.Append(ctx, *e); err != nil {
		r.uncertain = !errors.Is(err, c.ErrAppendNotStarted)
		return err
	}
	r.sequence++
	if e.Result != nil {
		r.out.EvidenceIDs = append(r.out.EvidenceIDs, e.Result.EvidenceID)
	}
	return nil
}

func (r *run) exhausted(reason string) error {
	r.out.Status = c.StatusBudgetExhausted
	return errors.New(reason)
}

func (r *run) investigate(ctx context.Context, w c.WorkerSpec) (err error) {
	if r.OnStarted != nil {
		if err = r.OnStarted(w.RunID); err != nil {
			return err
		}
	}
	if r.worker, err = r.Environment.Provision(ctx, w); err != nil {
		return err
	}
	if r.worker == nil {
		return errors.New("no worker")
	}
	inv, err := r.worker.Inventory(ctx)
	if err != nil {
		return err
	}
	r.input.Inventory = r.inv(inv)
	err = r.emit(ctx, &c.Event{Kind: c.EventInventory, Inventory: &r.input.Inventory})
	limit := r.spec.MaxTokens
	failures := 0 // consecutive failed model requests, for backoff
	for err == nil {
		remaining := limit - r.out.Tokens
		switch {
		case r.out.Iterations >= r.spec.MaxIterations:
			return r.exhausted("iteration limit exhausted")
		case limit > 0 && remaining <= 0:
			return r.exhausted("token limit exhausted")
		}
		if err = r.collect(ctx, ctx, false); err != nil {
			return err
		}
		d, modelErr := r.Model.Decide(ctx, r.input)
		if !errors.Is(modelErr, c.ErrModelRequest) {
			// Transport failures leave the current decision and its feedback pending.
			r.out.Iterations++
			failures = 0
			r.input.Feedback = ""
		}
		r.out.Unmetered += d.Unmetered
		r.out.Uncosted += d.Uncosted
		r.out.Tokens += min(max(d.Tokens, 0), math.MaxInt-r.out.Tokens)
		if d.CachedTokens != nil {
			r.out.CachedTokens += min(max(*d.CachedTokens, 0), math.MaxInt-r.out.CachedTokens)
			r.out.CacheUsageResponses++
		}
		r.out.Cost = c.AddUSD(r.out.Cost, d.Cost)
		if strings.TrimSpace(d.Reasoning) != "" {
			if err = r.emit(ctx, &c.Event{Kind: c.EventReasoning, Message: r.text(d.Reasoning), Batch: r.out.Iterations}); err != nil {
				return err
			}
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case limit > 0 && d.Tokens > remaining:
			return r.exhausted("provider exceeded remaining token allowance")
		case limit > 0 && d.Tokens <= 0:
			// A failed request may still have been billed. With a token limit, stop.
			return errors.Join(modelErr, errors.New("provider did not report positive token usage"))
		case limit == 0 && errors.Is(modelErr, c.ErrModelRequest):
			msg, _ := bounded(r.text(modelErr.Error()), maxDiagnosticBytes)
			r.requestFailures = append(r.requestFailures, msg)
			failures++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second << min(failures-1, 5)):
			}
			continue
		case modelErr != nil && !errors.Is(modelErr, c.ErrModelProtocol):
			return modelErr
		case modelErr != nil || (len(d.Calls) == 0) == (d.Report == ""):
			r.input.Feedback = "Previous model response did not follow the decision protocol. Return a valid decision using the specified format."
			msg := r.input.Feedback
			if modelErr != nil {
				msg = modelErr.Error() + "\nRejected response detail (redacted): " + d.Diagnostic
			}
			msg, _ = bounded(r.text(msg), maxDiagnosticBytes)
			err = r.emit(ctx, &c.Event{Kind: c.EventProtocolRejected, Tokens: d.Tokens, Cost: d.Cost, Message: msg})
		case d.Report != "":
			report := r.text(d.Report)
			if err = r.emit(ctx, &c.Event{Kind: c.EventReport, Message: report, Tokens: d.Tokens, Cost: d.Cost}); err != nil {
				return err
			}
			r.out.Status, r.out.Report = c.StatusComplete, report
			return nil
		default:
			err = r.batch(ctx, d, inv.Workspace)
		}
	}
	return err
}

func (r *run) batch(ctx context.Context, d c.Decision, workspace string) error {
	// Reserve safe IDs first so generated IDs can't shadow later calls.
	reserved := map[string]bool{}
	for _, call := range d.Calls {
		if call.ID != "" && r.text(call.ID) == call.ID {
			if reserved[call.ID] {
				return errors.New("duplicate tool call ID")
			}
			reserved[call.ID] = true
		}
	}
	batch := r.out.Iterations
	for i, call := range d.Calls {
		if !reserved[call.ID] {
			call.ID = fmt.Sprintf("call_%d_%d", batch, i+1)
			for reserved[call.ID] {
				call.ID += "_"
			}
		}
		cmd := c.Command{Shell: call.Command.Shell, CWD: workspace}
		if r.hostSecret(cmd.Shell) {
			return errors.New("model command contains a host-only secret")
		}
		display := c.Command{Shell: r.text(cmd.Shell), CWD: r.text(cmd.CWD)}
		intent := c.Event{Kind: c.EventCommand, Command: &display, Tokens: d.Tokens, Cost: d.Cost, Message: r.text(d.Content), Batch: batch, ToolCallID: call.ID}
		if err := r.emit(ctx, &intent); err != nil {
			return err
		}
		d.Tokens, d.Cost, d.Content = 0, "", ""
		ok := r.Sentinel.Allow(ctx, cmd, display)
		if r.Sentinel.Mode == c.SentinelPrompt {
			answer := map[bool]string{true: "allowed", false: "denied"}[ok]
			if err := r.emit(ctx, &c.Event{Kind: c.EventCommandApproval, Message: answer, Batch: batch, ToolCallID: call.ID}); err != nil {
				return err
			}
		}
		res := c.Result{ExitCode: 126, Stderr: "Permission denied: command was not executed.\n"}
		var err error
		if ok {
			res, err = r.worker.Exec(ctx, cmd)
		}
		// Remember handles before committing so cancellation can still be audited.
		dir := cmp.Or(res.CompletedCapture, res.JobDirectory)
		j := &job{batch: batch, id: call.ID, dir: dir, exit: res.ExitCode, duration: res.Duration, foreground: res.CompletedCapture != ""}
		res.CompletedCapture = ""
		if j.dir != "" {
			r.jobs = append(r.jobs, j)
		}
		if err != nil {
			return err
		}
		res.EvidenceAlias = fmt.Sprintf("E%d", len(r.input.History)+1)
		if err = r.emit(ctx, &c.Event{Kind: c.EventResult, Command: &display, Result: &res, Batch: batch, ToolCallID: call.ID}); err != nil {
			return err
		}
		r.input.History = append(r.input.History, c.Exchange{Command: display, Result: res, Batch: batch, ToolCallID: call.ID, AssistantContent: intent.Message})
		if j.foreground {
			j.recorded = true
			if err = r.observe(ctx, ctx, j, false); err != nil {
				return err
			}
		}
	}
	return nil
}

type job struct {
	batch              int
	exit               int
	id                 string
	dir                string
	duration           time.Duration
	foreground         bool
	recorded           bool
	retrying           bool
	lastObservationErr error
}

func (r *run) collect(ctx, audit context.Context, final bool) error {
	r.jobs = slices.DeleteFunc(r.jobs, func(j *job) bool { return j.dir == "" })
	if r.uncertain && len(r.jobs) > 0 {
		return errors.New("previous event append outcome unknown")
	}
	for _, j := range r.jobs {
		if err := r.observe(ctx, audit, j, final); err != nil {
			return err
		}
	}
	return audit.Err()
}

func (r *run) observe(ctx, audit context.Context, j *job, final bool) error {
	collector, _ := r.worker.(c.JobCollector)
	emit := func(kind c.EventKind, msg string, res *c.Result) error {
		e := c.Event{Kind: kind, Message: r.text(msg), Result: res, Batch: j.batch, ToolCallID: j.id}
		err := r.emit(audit, &e)
		if err == nil && !final && !j.foreground {
			r.input.JobUpdates = append(r.input.JobUpdates, c.JobUpdate{AfterExchange: len(r.input.History), Event: e})
		}
		return err
	}
	if !j.recorded {
		var result c.Result
		ready, err := false, ctx.Err()
		if collector != nil && err == nil {
			result, ready, err = collector.ObserveJob(ctx, j.dir)
			if result.ExitCode >= 0 {
				j.exit = result.ExitCode
			}
			j.duration = cmp.Or(max(result.Duration, 0), j.duration)
		}
		j.lastObservationErr = cmp.Or(err, j.lastObservationErr)
		if !ready && !final {
			return nil
		}
		msg := "completed job output collected"
		captured := ready && err == nil
		if !captured {
			result = c.Result{ExitCode: j.exit}
			msg = "job output unavailable before worker cleanup"
			if j.exit < 0 {
				msg += "; exit status unknown"
			}
		}
		if j.lastObservationErr != nil {
			msg += "; observation failed: " + j.lastObservationErr.Error()
		}
		result.Duration, result.JobDirectory = j.duration, j.dir
		if e := emit(c.EventJobResult, msg, &result); e != nil {
			return e
		}
		if !captured {
			j.dir = ""
			return nil
		}
		j.recorded = true
	}
	if collector == nil || ctx.Err() != nil {
		return nil
	}
	if collector.ReleaseJob(ctx, j.dir) != nil {
		if j.retrying {
			return nil
		}
		err := emit(c.EventJobReleaseFailed, "unable to remove job capture; cleanup will retry", nil)
		j.retrying = err == nil
		return err
	}
	if err := emit(c.EventJobReleased, "completed job capture directory removed: "+j.dir, nil); err != nil {
		return err
	}
	j.dir = ""
	return nil
}
