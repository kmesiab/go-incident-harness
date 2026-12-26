package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const cleanupTimeout = 15 * time.Second
const maxDiagnosticBytes = 64 << 10

// runRecord owns event identity, ordering, and final durable run state.
type runRecord struct {
	store       contract.Store
	id          string
	sequence    int
	redactor    redactor
	outputLimit int
	// An append that returned an error after reaching the store can have an
	// uncertain commit outcome. Never start a teardown append in that case.
	appendUncertain bool
}

// emit sanitizes raw event payloads before persistence. History reuses the
// committed values. The engine supplies normalized tool-call IDs.
func (r *runRecord) emit(ctx context.Context, ev contract.Event) (contract.Event, error) {
	return r.append(ctx, r.sanitize(ev))
}

// emitResult reuses the exact sanitized command from the committed intent.
// The result is still sanitized before persistence.
func (r *runRecord) emitResult(ctx context.Context, intent contract.Event, result contract.Result) (contract.Event, error) {
	ev := r.sanitize(contract.Event{Kind: contract.EventResult, Result: &result, Batch: intent.Batch, ToolCallID: intent.ToolCallID})
	command := *intent.Command
	ev.Command = &command
	return r.append(ctx, ev)
}

func (r *runRecord) sanitize(ev contract.Event) contract.Event {
	ev.Task = r.redactor.text(ev.Task)
	// An approval is a trusted state, not free-form message text.
	if ev.Kind != contract.EventCommandApproval || (ev.Message != "allowed" && ev.Message != "denied") {
		ev.Message = r.redactor.text(ev.Message)
	}
	if ev.Kind == contract.EventProtocolRejected {
		ev.Message, _ = bounded(ev.Message, maxDiagnosticBytes)
	}
	if ev.Metadata != nil {
		metadata := r.redactor.metadata(*ev.Metadata)
		ev.Metadata = &metadata
	}
	if ev.Inventory != nil {
		inventory := r.redactor.inv(*ev.Inventory)
		ev.Inventory = &inventory
	}
	if ev.Command != nil {
		command := contract.Command{Shell: r.redactor.text(ev.Command.Shell), CWD: r.redactor.text(ev.Command.CWD)}
		ev.Command = &command
	}
	if ev.Result != nil {
		result := r.redactor.result(*ev.Result, r.outputLimit)
		ev.Result = &result
	}
	return ev
}

func (r *runRecord) append(ctx context.Context, ev contract.Event) (contract.Event, error) {
	ev.RunID = r.id
	ev.Sequence = r.sequence + 1
	ev.At = time.Now().UTC()
	// A canceled context before Store.Append is a known non-write. A fresh
	// teardown context can still record pending work at this sequence.
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	if err := r.store.Append(ctx, ev); err != nil {
		if !errors.Is(err, contract.ErrAppendNotStarted) {
			r.appendUncertain = true
		}
		return ev, err
	}
	r.sequence = ev.Sequence
	r.appendUncertain = false
	return ev, nil
}
func (r *runRecord) nextEvidenceID() string {
	return fmt.Sprintf("%s-%06d", r.id, r.sequence+1)
}
func (r *runRecord) fail(out contract.RunResult, status contract.RunStatus, err error) (contract.RunResult, error) {
	out.Status = status
	message := r.redactor.text(err.Error())
	out.Report = "Investigation incomplete: " + message
	return out, errors.New(message)
}
func (r *runRecord) addFailure(out *contract.RunResult, err *error, prefix string, cause error) {
	msg := prefix + r.redactor.text(cause.Error())
	out.Status = contract.StatusIncomplete
	out.Report += "\n" + msg
	*err = errors.Join(*err, errors.New(msg))
}
func (r *runRecord) finish(parent context.Context, out *contract.RunResult, err *error) {
	out.FinishedAt = time.Now().UTC()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
	defer cancel()
	if e := r.store.Finish(ctx, *out); e != nil {
		r.addFailure(out, err, "final record persistence failed: ", e)
		return
	}
	out.Finalized = true
}
