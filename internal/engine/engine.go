// Package engine orchestrates a bounded investigation. It does not implement
// tool-specific reasoning or authorize production writes.
package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

type Dependencies struct {
	Model       contract.Model
	Environment contract.Environment
	Store       contract.Store
	Sentinel    Sentinel
	OnStarted   func(runID string) error // after storing the started event, before provisioning
}
type Spec struct {
	Worker        contract.WorkerSpec
	Instructions  string
	Task          string
	Timeout       time.Duration
	MaxIterations int
	MaxTokens     int
	Secrets       []string
	Metadata      *contract.RunMetadata
}

func runID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Run provisions exactly one worker and always closes it before finishing the
// durable record. Provider failures and exhausted budgets remain explicit.
func Run(parent context.Context, deps Dependencies, spec Spec) (out contract.RunResult, err error) {
	if err = validate(spec, deps); err != nil {
		return out, err
	}
	id, e := runID()
	if e != nil {
		return out, e
	}
	spec.Worker.RunID = id
	out = contract.RunResult{RunID: id, Status: contract.StatusIncomplete, StartedAt: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(parent, spec.Timeout)
	defer cancel()
	r := newRedactor(spec.Secrets, spec.Worker.Env, spec.Worker.PublicEnvKeys)
	var w contract.Worker
	var executor *commandExecutor
	record := runRecord{store: deps.Store, id: id, redactor: r, outputLimit: spec.Worker.MaxOutputBytes}
	started, e := record.emit(ctx, contract.Event{Kind: contract.EventStarted, Task: spec.Task, Metadata: spec.Metadata})
	if e != nil {
		// Only a confirmed started event publishes a successful run identity.
		// A commit with uncertain outcome may nevertheless be replayable;
		// disclose the candidate ID in the error, not the result or callbacks.
		if record.appendUncertain {
			return contract.RunResult{}, fmt.Errorf("started event append outcome uncertain (run_id=%s): %s", id, r.text(e.Error()))
		}
		return contract.RunResult{}, errors.New(r.text(e.Error()))
	}
	defer func() {
		if executor != nil {
			if e := executor.collectJobs(parent, &out); e != nil {
				record.addFailure(&out, &err, "job observation audit failed: ", e)
			}
		}
		if w != nil {
			if e := w.Close(); e != nil {
				record.addFailure(&out, &err, "worker cleanup failed: ", e)
			}
		}
		record.finish(parent, &out, &err)
	}()
	task := started.Task
	if deps.OnStarted != nil {
		if e = deps.OnStarted(id); e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
	}
	w, e = deps.Environment.Provision(ctx, spec.Worker)
	if e != nil {
		return record.fail(out, contract.StatusIncomplete, e)
	}
	if w == nil {
		return record.fail(out, contract.StatusIncomplete, errors.New("worker provisioning returned no worker"))
	}
	inv, e := w.Inventory(ctx)
	if e != nil {
		return record.fail(out, contract.StatusIncomplete, e)
	}
	inventory, e := record.emit(ctx, contract.Event{Kind: contract.EventInventory, Inventory: &inv})
	if e != nil {
		return record.fail(out, contract.StatusIncomplete, e)
	}
	inv = *inventory.Inventory
	budget := runBudget{maxTokens: spec.MaxTokens}
	executor = &commandExecutor{
		worker: w, sentinel: deps.Sentinel, workspace: spec.Worker.Workspace,
		hostSecrets: spec.Secrets, record: &record,
	}
	history := []contract.Exchange{}
	feedback := ""
	for out.Iterations < spec.MaxIterations {
		if e = ctx.Err(); e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
		remaining, e := budget.remaining(out)
		if e != nil {
			return record.fail(out, contract.StatusBudgetExhausted, e)
		}
		if e = executor.collectReadyJobs(ctx, &out, len(history)); e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
		if e = ctx.Err(); e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
		decision, e := deps.Model.Decide(ctx, contract.Input{
			Instructions: r.text(spec.Instructions), Task: task, Inventory: inv,
			History:    append([]contract.Exchange(nil), history...),
			JobUpdates: append([]contract.JobUpdate(nil), executor.jobUpdates...), Feedback: feedback,
		})
		if budgetErr := budget.account(&out, decision.Tokens, remaining); budgetErr != nil {
			return record.fail(out, contract.StatusBudgetExhausted, budgetErr)
		}
		if e != nil {
			if errors.Is(e, contract.ErrModelProtocol) && budget.acceptsUsage(decision.Tokens) && ctx.Err() == nil {
				// Preserve rejected visible tool arguments for diagnosis, never as
				// trusted feedback. Redact before bounding.
				message := e.Error()
				if decision.Diagnostic != "" {
					message += "\nRejected response detail (redacted): " + decision.Diagnostic
				}
				if _, auditErr := record.emit(ctx, contract.Event{Kind: contract.EventProtocolRejected, Message: message, Tokens: decision.Tokens}); auditErr != nil {
					return record.fail(out, contract.StatusIncomplete, auditErr)
				}
				feedback = "Previous model response did not follow the decision protocol. Return a valid decision using the specified format."
				continue
			}
			return record.fail(out, contract.StatusIncomplete, e)
		}
		if !budget.acceptsUsage(decision.Tokens) {
			return record.fail(out, contract.StatusIncomplete, errors.New("provider did not report positive token usage"))
		}
		if e = ctx.Err(); e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
		report := decision.Report
		calls := decision.Calls
		if (len(calls) == 0) == (report == "") {
			feedback = "Previous response must request shell commands or provide the final response."
			if _, e = record.emit(ctx, contract.Event{Kind: contract.EventProtocolRejected, Message: feedback, Tokens: decision.Tokens}); e != nil {
				return record.fail(out, contract.StatusIncomplete, e)
			}
			continue
		}
		if len(calls) == 0 {
			recordedReport, e := record.emit(ctx, contract.Event{Kind: contract.EventReport, Message: report, Tokens: decision.Tokens})
			if e != nil {
				return record.fail(out, contract.StatusIncomplete, e)
			}
			out.Report = recordedReport.Message
			out.Status = contract.StatusComplete
			return out, nil
		}
		feedback = ""
		history, e = executor.executeBatch(ctx, &out, decision, history)
		if e != nil {
			return record.fail(out, contract.StatusIncomplete, e)
		}
	}
	return record.fail(out, contract.StatusBudgetExhausted, errors.New("iteration limit exhausted"))
}
