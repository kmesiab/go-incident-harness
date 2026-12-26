package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// commandExecutor mediates shell execution, preserving native shell commands
// and recording the redacted intent and result before extending model history.
type commandExecutor struct {
	worker      contract.Worker
	sentinel    Sentinel
	workspace   string
	hostSecrets []string
	record      *runRecord
	pendingJobs []pendingJob
	jobUpdates  []contract.JobUpdate
}

func (x *commandExecutor) executeBatch(ctx context.Context, out *contract.RunResult, decision contract.Decision, history []contract.Exchange) ([]contract.Exchange, error) {
	record := x.record
	r := record.redactor
	calls := decision.Calls
	batch := out.Iterations
	content := decision.Content
	// Reserve every safe provider ID before assigning replacements.
	// Reject an ambiguous batch before recording or executing any command.
	ids := make([]string, len(calls))
	usedIDs := make(map[string]bool, len(calls))
	for i, call := range calls {
		if call.ID == "" || r.text(call.ID) != call.ID {
			continue
		}
		if usedIDs[call.ID] {
			return history, errors.New("duplicate tool call ID")
		}
		usedIDs[call.ID] = true
		ids[i] = call.ID
	}
	for i, call := range calls {
		if e := ctx.Err(); e != nil {
			return history, e
		}
		callID := ids[i]
		if callID == "" {
			// A provider may omit an ID. Never pass a secret embedded in an ID.
			callID = fmt.Sprintf("call_%d_%d", batch, i+1)
			for usedIDs[callID] {
				callID += "_"
			}
			usedIDs[callID] = true
		}
		command := call.Command
		command.CWD = x.workspace // audit metadata; the shell command controls navigation
		for _, secret := range x.hostSecrets {
			if contract.ContainsHostSecret(command.Shell, secret) {
				return history, errors.New("model command contains a host-only secret")
			}
		}
		// Account one model reply once, not once per command in the reply.
		tokens, preamble := 0, ""
		if i == 0 {
			tokens, preamble = decision.Tokens, content
		}
		// Write the intent before executing, so interrupted work remains auditable.
		intent, e := record.emit(ctx, contract.Event{Kind: contract.EventCommand, Command: &command, Tokens: tokens, Batch: batch, ToolCallID: callID, Message: preamble})
		if e != nil {
			return history, e
		}
		allowed := x.sentinel.Allow(ctx, command, *intent.Command)
		if ctx.Err() != nil {
			return history, ctx.Err()
		}
		if x.sentinel.Mode == contract.SentinelPrompt {
			approval := "denied"
			if allowed {
				approval = "allowed"
			}
			if _, e = record.emit(ctx, contract.Event{Kind: contract.EventCommandApproval, Message: approval, Batch: batch, ToolCallID: callID}); e != nil {
				return history, e
			}
		}
		result := contract.Result{ExitCode: 126, Stderr: "Permission denied: command was not executed.\n"}
		if allowed {
			result, e = x.worker.Exec(ctx, command)
		}
		result.EvidenceID = record.nextEvidenceID()
		result.EvidenceAlias = fmt.Sprintf("E%d", len(history)+1)
		// An issued handle belongs to the committed intent even when
		// cancellation prevents recording its first observation. Teardown can
		// still audit it if the failed append is known not to have started.
		completed := result.CompletedCapture != ""
		directory := result.JobDirectory
		if completed {
			directory = result.CompletedCapture
			result.CompletedCapture = ""
		}
		if directory != "" {
			x.pendingJobs = append(x.pendingJobs, pendingJob{directory: directory, exitCode: result.ExitCode, duration: result.Duration, batch: batch, toolCallID: callID, foreground: completed})
		}
		if e != nil {
			return history, e
		}
		recorded, e := record.emitResult(ctx, intent, result)
		if e != nil {
			return history, e
		}
		out.EvidenceIDs = append(out.EvidenceIDs, recorded.Result.EvidenceID)
		history = append(history, contract.Exchange{Command: *intent.Command, Result: *recorded.Result, Batch: batch, ToolCallID: callID, AssistantContent: intent.Message})
		if completed {
			job := &x.pendingJobs[len(x.pendingJobs)-1]
			job.phase = jobRecorded
			if collector, capable := x.worker.(contract.JobCollector); capable {
				if e = x.releaseJob(ctx, ctx, out, collector, job, len(history), false); e != nil {
					return history, e
				}
			}
			if job.phase == jobFinished {
				x.pendingJobs = x.pendingJobs[:len(x.pendingJobs)-1]
			}
		}
	}
	return history, nil
}

type jobPhase uint8

const (
	jobWaiting jobPhase = iota
	jobRecorded
	jobReleaseFailed
	jobFinished
)

// pendingJob associates an issued handle with its original tool call.
type pendingJob struct {
	directory  string
	exitCode   int
	duration   time.Duration
	batch      int
	toolCallID string
	phase      jobPhase
	foreground bool
}

// collectJobs records final observations before worker teardown, using bounded
// cleanup contexts even when the investigation was canceled.
func (x *commandExecutor) collectJobs(parent context.Context, out *contract.RunResult) error {
	if len(x.pendingJobs) == 0 {
		return nil
	}
	if x.record.appendUncertain {
		return errors.New("pending job observations not recorded: previous event append outcome unknown")
	}
	observeCtx, stopObserve := context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
	defer stopObserve()
	auditCtx, stopAudit := context.WithTimeout(context.WithoutCancel(parent), 2*cleanupTimeout)
	defer stopAudit()
	return x.observeJobs(observeCtx, auditCtx, out, 0, true)
}

// collectReadyJobs observes only harness-issued handles between model turns.
// Open streams remain in the worker; completed captures are removed only after
// durable publication. Original model-facing tool results are never rewritten.
func (x *commandExecutor) collectReadyJobs(ctx context.Context, out *contract.RunResult, historyCount int) error {
	return x.observeJobs(ctx, ctx, out, historyCount, false)
}

func (x *commandExecutor) observeJobs(observeCtx, auditCtx context.Context, out *contract.RunResult, historyCount int, final bool) error {
	defer func() {
		x.pendingJobs = slices.DeleteFunc(x.pendingJobs, func(job pendingJob) bool { return job.phase == jobFinished })
	}()
	collector, capable := x.worker.(contract.JobCollector)
	for i := range x.pendingJobs {
		job := &x.pendingJobs[i]
		if job.phase == jobWaiting {
			result := contract.Result{ExitCode: job.exitCode, Duration: job.duration}
			ready, terminalFailure := false, false
			var observeErr error
			if capable && observeCtx.Err() == nil {
				var observed contract.Result
				var complete bool
				observed, complete, observeErr = collector.ObserveJob(observeCtx, job.directory)
				if observed.ExitCode >= 0 {
					result.ExitCode = observed.ExitCode
					job.exitCode = observed.ExitCode
					if observed.Duration > 0 {
						job.duration = observed.Duration
						result.Duration = observed.Duration
					}
				}
				if complete {
					if observeErr == nil {
						result, ready = observed, true
						if result.Duration == 0 {
							result.Duration = job.duration
						}
					} else {
						terminalFailure = true
					}
				}
			}
			if !ready && !terminalFailure && !final {
				continue
			}
			message := "completed job output collected"
			if terminalFailure {
				message = "job output unavailable; observation failed: " + observeErr.Error()
				if result.ExitCode < 0 {
					message += "; exit status unknown"
				}
			} else if !ready {
				message = "job output unavailable before worker cleanup"
				if result.ExitCode < 0 {
					message += "; exit status unknown"
				}
				if observeErr != nil {
					message += "; observation failed: " + observeErr.Error()
				} else if observeCtx.Err() != nil {
					message += "; observation unavailable: " + observeCtx.Err().Error()
				} else if !capable {
					message += "; worker does not support job observation"
				}
			}
			result.JobDirectory = job.directory
			result.EvidenceID = x.record.nextEvidenceID()
			if err := x.emitJobEvent(auditCtx, out, job, contract.EventJobResult, message, &result, historyCount, final); err != nil {
				return err
			}
			if !ready {
				job.phase = jobFinished
				continue
			}
			job.phase = jobRecorded
		}
		if !capable || observeCtx.Err() != nil {
			continue
		}
		if err := x.releaseJob(observeCtx, auditCtx, out, collector, job, historyCount, final); err != nil {
			return err
		}
	}
	return nil
}

func (x *commandExecutor) releaseJob(observeCtx, auditCtx context.Context, out *contract.RunResult, collector contract.JobCollector, job *pendingJob, historyCount int, final bool) error {
	if observeCtx.Err() != nil {
		return nil
	}
	if releaseErr := collector.ReleaseJob(observeCtx, job.directory); releaseErr != nil {
		if job.phase != jobReleaseFailed {
			if err := x.emitJobEvent(auditCtx, out, job, contract.EventJobReleaseFailed, "unable to remove job capture; cleanup will retry", nil, historyCount, final); err != nil {
				return err
			}
			job.phase = jobReleaseFailed
		}
		return nil
	}
	if err := x.emitJobEvent(auditCtx, out, job, contract.EventJobReleased, "completed job capture directory removed: "+job.directory, nil, historyCount, final); err != nil {
		return err
	}
	job.phase = jobFinished
	return nil
}

func (x *commandExecutor) emitJobEvent(ctx context.Context, out *contract.RunResult, job *pendingJob, kind contract.EventKind, message string, result *contract.Result, historyCount int, final bool) error {
	event, err := x.record.emit(ctx, contract.Event{Kind: kind, Result: result, Batch: job.batch, ToolCallID: job.toolCallID, Message: message})
	if err != nil {
		return err
	}
	if event.Result != nil {
		out.EvidenceIDs = append(out.EvidenceIDs, event.Result.EvidenceID)
	}
	if !final && !job.foreground {
		x.jobUpdates = append(x.jobUpdates, contract.JobUpdate{AfterExchange: historyCount, Event: event})
	}
	return nil
}
