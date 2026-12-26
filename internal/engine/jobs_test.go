package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

type collectingWorker struct {
	*fakeWorker
	observe func(context.Context, string) (contract.Result, bool, error)
	release func(context.Context, string) error
}

func (w collectingWorker) ObserveJob(ctx context.Context, dir string) (contract.Result, bool, error) {
	return w.observe(ctx, dir)
}
func (w collectingWorker) ReleaseJob(ctx context.Context, dir string) error {
	return w.release(ctx, dir)
}

// The terminal adapter's real supervisor and metadata collection are tested
// separately. This test exercises the engine's durable audit and cancellation
// ordering without a live model or Docker daemon.
func TestOutstandingJobAuditBeforeCleanup(t *testing.T) {
	tests := []struct {
		name        string
		cancel      bool
		complete    bool
		initialCode int
		finalCode   int
		duration    time.Duration
	}{
		{name: "completed", complete: true, initialCode: -1, finalCode: 7},
		{name: "completed capture retains known duration", complete: true, initialCode: 4, finalCode: 4, duration: 650 * time.Millisecond},
		{name: "capture pending with known status", initialCode: 4, finalCode: -1, duration: 650 * time.Millisecond},
		{name: "canceled with known status", cancel: true, initialCode: 4, finalCode: -1, duration: 650 * time.Millisecond},
		{name: "canceled with unknown status", cancel: true, initialCode: -1, finalCode: -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const dir = "/tmp/issued-job"
			fw := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
				if c.Shell != "run-command" {
					t.Fatalf("unexpected command: %q", c.Shell)
				}
				return contract.Result{ExitCode: tc.initialCode, Duration: tc.duration, Running: tc.initialCode == -1, JobDirectory: dir}, nil
			}}
			count, releases := 0, 0
			store := &fakeStore{}
			w := collectingWorker{fakeWorker: fw, observe: func(collectCtx context.Context, handle string) (contract.Result, bool, error) {
				count++
				if collectCtx.Err() != nil || fw.closed != 0 || handle != dir {
					t.Fatalf("job collection after cancellation/cleanup or wrong handle: %v %d %q", collectCtx.Err(), fw.closed, handle)
				}
				if tc.complete {
					return contract.Result{ExitCode: tc.finalCode, Stdout: "example-secret"}, true, nil
				}
				return contract.Result{ExitCode: tc.finalCode}, false, nil
			}, release: func(_ context.Context, handle string) error {
				releases++
				last := store.events[len(store.events)-1]
				if handle != dir || last.Kind != contract.EventJobResult || last.Result.Stdout != "[REDACTED]" || fw.closed != 0 {
					t.Fatalf("release before durable redacted result: %+v", last)
				}
				return nil
			}}
			requests := 0
			result, err := Run(ctx, Dependencies{
				Store:       store,
				Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
				Model: modelFn(func(_ context.Context, in contract.Input) (contract.Decision, error) {
					requests++
					if requests == 1 {
						return contract.Decision{Calls: []contract.CommandCall{{ID: "original-call", Command: contract.Command{Shell: "run-command"}}}, Tokens: 10}, nil
					}
					if requests != 2 || len(in.History) != 1 || in.History[0].Result.JobDirectory != dir || in.History[0].Result.ExitCode != tc.initialCode {
						t.Fatalf("original model-visible observation changed: %+v", in.History)
					}
					if tc.complete {
						if len(in.JobUpdates) != 2 || in.JobUpdates[0].AfterExchange != 1 || in.JobUpdates[0].Event.Kind != contract.EventJobResult ||
							in.JobUpdates[1].Event.Kind != contract.EventJobReleased || in.JobUpdates[0].Event.Result.Stdout != "[REDACTED]" {
							t.Fatalf("model-facing completed job update missing: %+v", in.JobUpdates)
						}
					} else if len(in.JobUpdates) != 0 {
						t.Fatalf("incomplete capture sent to model: %+v", in.JobUpdates)
					}
					if tc.cancel {
						cancel()
					}
					return contract.Decision{Report: "done", Tokens: 10}, nil
				}),
			}, baseSpec())
			wantCount, wantReleases := 2, 0
			if tc.complete {
				wantCount, wantReleases = 1, 1
			}
			if (err != nil) != tc.cancel || count != wantCount || releases != wantReleases || requests != 2 || fw.closed != 1 || fw.calls != 1 || !result.Finalized || len(result.EvidenceIDs) != 2 {
				t.Fatalf("job lifecycle failed: result=%+v err=%v collected=%d releases=%d requests=%d closed=%d calls=%d", result, err, count, releases, requests, fw.closed, fw.calls)
			}
			first := store.events[3]
			var last contract.Event
			for _, e := range store.events {
				if e.Kind == contract.EventJobResult {
					last = e
				}
			}
			expectedCode := tc.finalCode
			if expectedCode < 0 {
				expectedCode = tc.initialCode
			}
			if first.Kind != contract.EventResult || first.Result.ExitCode != tc.initialCode || first.Result.EvidenceID != result.EvidenceIDs[0] ||
				last.Kind != contract.EventJobResult || last.Batch != first.Batch || last.ToolCallID != first.ToolCallID || last.Result.ExitCode != expectedCode || last.Result.Duration != tc.duration ||
				last.Result.Running || last.Result.JobDirectory != dir || last.Result.EvidenceID != result.EvidenceIDs[1] {
				t.Fatalf("uncorrelated or lost job event: first=%+v last=%+v", first, last)
			}
			if tc.complete {
				if last.Result.Stdout != "[REDACTED]" || !strings.Contains(last.Message, "collected") {
					t.Fatalf("completed observation lost or unredacted: %+v", last)
				}
			} else if last.Result.Stdout != "" || !strings.Contains(last.Message, "unavailable") || (expectedCode < 0 && !strings.Contains(last.Message, "unknown")) {
				t.Fatalf("unavailable output or status was misreported: %+v", last)
			}
			assertNoPersistedSecrets(t, store, "example-secret")
		})
	}
}

// Multiple completed jobs are observed before the next model call. A release
// failure does not repeat the observation or alter the original tool history.
func TestCompletedJobsReclaimedBetweenTurns(t *testing.T) {
	store := &fakeStore{}
	fw := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
		if c.Shell == "continue" {
			return contract.Result{Stdout: "continued"}, nil
		}
		return contract.Result{Running: true, ExitCode: -1, JobDirectory: "/tmp/" + c.Shell}, nil
	}}
	observations := map[string]int{}
	releases := map[string]int{}
	w := collectingWorker{
		fakeWorker: fw,
		observe: func(_ context.Context, dir string) (contract.Result, bool, error) {
			observations[dir]++
			if dir == "/tmp/third" && observations[dir] == 1 {
				return contract.Result{ExitCode: -1}, false, nil
			}
			return contract.Result{ExitCode: 3, Stdout: "example-secret " + dir}, true, nil
		},
		release: func(_ context.Context, dir string) error {
			releases[dir]++
			var recorded bool
			for _, e := range store.events {
				if e.Kind == contract.EventJobResult && e.Result.JobDirectory == dir && e.Result.Stdout == "[REDACTED] "+dir {
					recorded = true
				}
			}
			if !recorded || fw.closed != 0 {
				t.Fatalf("release before durable observation: %s", dir)
			}
			if dir == "/tmp/second" && releases[dir] == 1 {
				return errors.New("release temporarily unavailable")
			}
			return nil
		},
	}
	requests := 0
	result, err := Run(context.Background(), Dependencies{
		Store:       store,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Model: modelFn(func(_ context.Context, in contract.Input) (contract.Decision, error) {
			requests++
			switch requests {
			case 1:
				var calls []contract.CommandCall
				for i, k := range []string{"first", "second", "third"} {
					calls = append(calls, contract.CommandCall{ID: fmt.Sprintf("call-%d", i), Command: contract.Command{Shell: k}})
				}
				return contract.Decision{Calls: calls, Tokens: 10}, nil
			case 2:
				if len(in.History) != 3 || len(in.JobUpdates) != 4 {
					t.Fatalf("first updates: history=%+v updates=%+v", in.History, in.JobUpdates)
				}
				for _, h := range in.History {
					if h.Result.ExitCode != -1 || !h.Result.Running {
						t.Fatal("native result changed")
					}
				}
				expected := []contract.EventKind{contract.EventJobResult, contract.EventJobReleased, contract.EventJobResult, contract.EventJobReleaseFailed}
				for i, u := range in.JobUpdates {
					if u.AfterExchange != 3 || u.Event.Kind != expected[i] {
						t.Fatalf("wrong update %d: %+v", i, u)
					}
				}
				return contract.Decision{Calls: []contract.CommandCall{{ID: "continue-call", Command: contract.Command{Shell: "continue"}}}, Tokens: 10}, nil
			case 3:
				if len(in.History) != 4 || len(in.JobUpdates) != 7 || in.History[3].Result.Stdout != "continued" {
					t.Fatalf("follow-up updates: history=%+v updates=%+v", in.History, in.JobUpdates)
				}
				for i, kind := range []contract.EventKind{contract.EventJobReleased, contract.EventJobResult, contract.EventJobReleased} {
					u := in.JobUpdates[4+i]
					if u.AfterExchange != 4 || u.Event.Kind != kind {
						t.Fatalf("wrong retry/final update: %+v", u)
					}
				}
				return contract.Decision{Report: "finished", Tokens: 10}, nil
			default:
				t.Fatal("unexpected model request")
				return contract.Decision{}, nil
			}
		}),
	}, baseSpec())
	if err != nil || result.Status != contract.StatusComplete || !result.Finalized || requests != 3 || fw.calls != 4 || fw.closed != 1 || len(result.EvidenceIDs) != 7 {
		t.Fatalf("run failed: %+v err=%v requests=%d calls=%d", result, err, requests, fw.calls)
	}
	if observations["/tmp/first"] != 1 || observations["/tmp/second"] != 1 || observations["/tmp/third"] != 2 ||
		releases["/tmp/first"] != 1 || releases["/tmp/second"] != 2 || releases["/tmp/third"] != 1 {
		t.Fatalf("duplicate or missing observations/releases: %v %v", observations, releases)
	}
	assertNoPersistedSecrets(t, store, "example-secret")
}

func TestCaptureNotReleasedBeforeEvidenceAppend(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failAt, releases int
	}{
		{name: "result append fails", failAt: 5, releases: 0},
		{name: "release audit append fails after result", failAt: 6, releases: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{failAt: tc.failAt}
			fw := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
				return contract.Result{ExitCode: -1, Running: true, JobDirectory: "/tmp/job"}, nil
			}}
			releases, requests := 0, 0
			w := collectingWorker{fakeWorker: fw,
				observe: func(context.Context, string) (contract.Result, bool, error) {
					return contract.Result{ExitCode: 7, Stdout: "example-secret"}, true, nil
				},
				release: func(context.Context, string) error {
					releases++
					last := store.events[len(store.events)-1]
					if last.Kind != contract.EventJobResult || last.Result.Stdout != "[REDACTED]" {
						t.Fatal("release before redacted durable append")
					}
					return nil
				},
			}
			result, err := Run(context.Background(), Dependencies{
				Store: store, Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
				Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
					requests++
					return contract.Decision{Calls: []contract.CommandCall{{ID: "first", Command: contract.Command{Shell: "work"}}}, Tokens: 10}, nil
				}),
			}, baseSpec())
			if err == nil || result.Status != contract.StatusIncomplete || releases != tc.releases || requests != 1 || fw.closed != 1 {
				t.Fatalf("unexpected run after persistence failure: %+v error=%v releases=%d requests=%d closed=%d", result, err, releases, requests, fw.closed)
			}
		})
	}
}

// interceptedStore allows a test to cancel just before the real SQLite BeginTx
// or to simulate an adapter losing confirmation after a successful commit.
type interceptedStore struct {
	contract.Store
	appendEvent func(context.Context, contract.Event) error
}

func (s interceptedStore) Append(ctx context.Context, e contract.Event) error {
	return s.appendEvent(ctx, e)
}

func TestCanceledJobAuditUsesFreshContext(t *testing.T) {
	for _, cancelAtStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel-before-BeginTx=%t", cancelAtStore), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st, err := store.New(filepath.Join(t.TempDir(), "run.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			fw := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
				return contract.Result{ExitCode: -1, Running: true, JobDirectory: "/tmp/" + c.Shell}, nil
			}}
			observations := 0
			var released []string
			w := collectingWorker{fakeWorker: fw, observe: func(observeCtx context.Context, dir string) (contract.Result, bool, error) {
				observations++
				if observeCtx.Err() != nil || fw.closed != 0 {
					t.Fatal("job observation used canceled context or closed worker")
				}
				if observations == 1 && !cancelAtStore {
					cancel()
				}
				return contract.Result{ExitCode: 7, Stdout: "example-secret " + dir}, true, nil
			}, release: func(releaseCtx context.Context, dir string) error {
				if releaseCtx.Err() != nil || fw.closed != 0 {
					t.Fatal("release after cancellation or cleanup")
				}
				released = append(released, dir)
				return nil
			}}
			requests := 0
			beforeBegin := false
			adapter := interceptedStore{Store: st, appendEvent: func(writeCtx context.Context, e contract.Event) error {
				if cancelAtStore && !beforeBegin && e.Kind == contract.EventJobResult {
					beforeBegin = true
					cancel()
					err := st.Append(writeCtx, e)
					if !errors.Is(err, contract.ErrAppendNotStarted) {
						t.Fatalf("expected pre-transaction rejection: %v", err)
					}
					return err
				}
				return st.Append(writeCtx, e)
			}}
			spec := baseSpec()
			spec.Timeout = 10 * time.Second
			result, err := Run(ctx, Dependencies{
				Store: adapter, Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
				Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
					requests++
					return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{
						{ID: "first", Command: contract.Command{Shell: "first"}},
						{ID: "second", Command: contract.Command{Shell: "second"}},
					}}, nil
				}),
			}, spec)
			if err == nil || result.Status != contract.StatusIncomplete || !result.Finalized || len(result.EvidenceIDs) != 4 ||
				observations != 3 || requests != 1 || fw.closed != 1 || fmt.Sprint(released) != "[/tmp/first /tmp/second]" {
				t.Fatalf("cleanup did not recover audit: result=%+v err=%v observations=%d requests=%d releases=%v", result, err, observations, requests, released)
			}
			events, err := st.Events(context.Background(), result.RunID)
			if err != nil || len(events) != 10 {
				t.Fatalf("unexpected durable events: %+v %v", events, err)
			}
			gotJobResults, gotReleases := 0, 0
			for i, e := range events {
				if e.Sequence != i+1 {
					t.Fatalf("event sequence gap: %+v", e)
				}
				switch e.Kind {
				case contract.EventJobResult:
					gotJobResults++
					if e.Result.ExitCode != 7 || !strings.HasPrefix(e.Result.Stdout, "[REDACTED] /tmp/") {
						t.Fatalf("job observation wrong or unredacted: %+v", e.Result)
					}
				case contract.EventJobReleased:
					gotReleases++
				}
			}
			if gotJobResults != 2 || gotReleases != 2 {
				t.Fatalf("duplicate or missing job records: results=%d releases=%d", gotJobResults, gotReleases)
			}
			durable, err := st.Get(context.Background(), result.RunID)
			if err != nil || durable.Status != contract.StatusIncomplete || len(durable.EvidenceIDs) != 4 {
				t.Fatalf("final durable report: %+v %v", durable, err)
			}
		})
	}
}

func TestUnconfirmedCommittedAppendIsNotRetried(t *testing.T) {
	st, err := store.New(filepath.Join(t.TempDir(), "run.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fw := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{ExitCode: -1, Running: true, JobDirectory: "/tmp/job"}, nil
	}}
	observations, releases, attempted, requests := 0, 0, 0, 0
	w := collectingWorker{fakeWorker: fw, observe: func(context.Context, string) (contract.Result, bool, error) {
		observations++
		return contract.Result{ExitCode: 7, Stdout: "example-secret"}, true, nil
	}, release: func(context.Context, string) error { releases++; return nil }}
	adapter := interceptedStore{Store: st, appendEvent: func(ctx context.Context, e contract.Event) error {
		if err := st.Append(ctx, e); err != nil {
			return err
		}
		if e.Kind == contract.EventJobResult {
			attempted++
			return errors.New("fixture lost append confirmation after commit")
		}
		return nil
	}}
	spec := baseSpec()
	spec.Timeout = 10 * time.Second
	result, err := Run(context.Background(), Dependencies{
		Store: adapter, Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
			requests++
			return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "one", Command: contract.Command{Shell: "work"}}}}, nil
		}),
	}, spec)
	if err == nil || !result.Finalized || result.Status != contract.StatusIncomplete || observations != 1 || releases != 0 || attempted != 1 || requests != 1 || fw.closed != 1 ||
		!strings.Contains(result.Report, "append outcome unknown") {
		t.Fatalf("uncertain append was retried or release occurred: result=%+v err=%v attempts=%d observations=%d releases=%d", result, err, attempted, observations, releases)
	}
	events, err := st.Events(context.Background(), result.RunID)
	if err != nil || len(events) != 5 || events[4].Kind != contract.EventJobResult || events[4].Result.Stdout != "[REDACTED]" {
		t.Fatalf("uncertain committed event absent or duplicated: %+v %v", events, err)
	}
}

func TestFinalObservationRecordsSanitizedError(t *testing.T) {
	st := &fakeStore{}
	fw := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{ExitCode: -1, Running: true, JobDirectory: "/tmp/job"}, nil
	}}
	observations := 0
	w := collectingWorker{fakeWorker: fw, observe: func(context.Context, string) (contract.Result, bool, error) {
		observations++
		if observations == 1 {
			return contract.Result{ExitCode: 4, Duration: 700 * time.Millisecond}, false, nil
		}
		return contract.Result{ExitCode: -1}, false, errors.New("transport lost example-secret")
	}, release: func(context.Context, string) error { t.Fatal("unavailable capture released"); return nil }}
	requests := 0
	result, err := Run(context.Background(), Dependencies{
		Store: st, Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
			requests++
			if requests == 1 {
				return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "one", Command: contract.Command{Shell: "work"}}}}, nil
			}
			return contract.Decision{Tokens: 10, Report: "done"}, nil
		}),
	}, baseSpec())
	if err != nil || !result.Finalized {
		t.Fatalf("run failed: %+v %v", result, err)
	}
	last := st.events[len(st.events)-1]
	if last.Kind != contract.EventJobResult || last.Result.ExitCode != 4 || last.Result.Duration != 700*time.Millisecond || observations != 2 ||
		!strings.Contains(last.Message, "observation failed: transport lost [REDACTED]") || strings.Contains(last.Message, "exit status unknown") {
		t.Fatalf("known status or observation error lost: %+v", last)
	}
	assertNoPersistedSecrets(t, st, "example-secret")
}

func TestCanceledInitialResultRetainsIssuedHandle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.New(filepath.Join(t.TempDir(), "run.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fw := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		cancel() // Command actually returned a handle, but its result cannot be appended.
		return contract.Result{Running: true, ExitCode: -1, JobDirectory: "/tmp/issued"}, nil
	}}
	requests, observations, releases := 0, 0, 0
	var runID string
	w := collectingWorker{fakeWorker: fw,
		observe: func(ctx context.Context, dir string) (contract.Result, bool, error) {
			observations++
			if ctx.Err() != nil || dir != "/tmp/issued" || fw.closed != 0 {
				t.Fatal("issued handle not observed during fresh teardown")
			}
			return contract.Result{ExitCode: 9, Stdout: "example-secret"}, true, nil
		},
		release: func(ctx context.Context, dir string) error {
			releases++
			events, err := st.Events(ctx, runID)
			if err != nil || len(events) != 4 || events[3].Kind != contract.EventJobResult || events[3].Result.JobDirectory != dir || events[3].Result.Stdout != "[REDACTED]" {
				t.Fatalf("released before durable final observation: %+v %v", events, err)
			}
			return nil
		},
	}
	spec := baseSpec()
	spec.Timeout = 10 * time.Second
	result, err := Run(ctx, Dependencies{
		Store: st,
		Environment: envFn(func(_ context.Context, spec contract.WorkerSpec) (contract.Worker, error) {
			runID = spec.RunID
			return w, nil
		}),
		Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
			requests++
			return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "issued-call", Command: contract.Command{Shell: "work"}}}}, nil
		}),
	}, spec)
	if err == nil || result.Status != contract.StatusIncomplete || !result.Finalized || fw.calls != 1 || fw.closed != 1 ||
		requests != 1 || observations != 1 || releases != 1 || len(result.EvidenceIDs) != 1 {
		t.Fatalf("canceled initial result lost or duplicated issued work: %+v err=%v requests=%d observations=%d releases=%d", result, err, requests, observations, releases)
	}
	events, err := st.Events(context.Background(), runID)
	if err != nil || len(events) != 5 {
		t.Fatalf("wrong event count: %+v %v", events, err)
	}
	intent, completed, released := events[2], events[3], events[4]
	if intent.Kind != contract.EventCommand || completed.Kind != contract.EventJobResult || released.Kind != contract.EventJobReleased ||
		completed.Batch != intent.Batch || completed.ToolCallID != intent.ToolCallID || released.ToolCallID != intent.ToolCallID ||
		completed.Result.ExitCode != 9 || completed.Result.EvidenceID != result.EvidenceIDs[0] {
		t.Fatalf("final observation disconnected from original intent: %+v %+v %+v", intent, completed, released)
	}
	for i, e := range events {
		if e.Sequence != i+1 || e.Kind == contract.EventResult {
			t.Fatalf("phantom initial result or sequence gap: %+v", e)
		}
	}
}

func TestForegroundCaptureReleasedOnlyAfterInitialResultCommit(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st, err := store.New(filepath.Join(t.TempDir(), "run.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			const dir = "/tmp/foreground-capture"
			fw := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
				if canceled {
					cancel()
				}
				return contract.Result{ExitCode: 7, Stdout: "example-secret", CompletedCapture: dir}, nil
			}}
			var runID string
			observations, releases, requests := 0, 0, 0
			w := collectingWorker{fakeWorker: fw,
				observe: func(ctx context.Context, handle string) (contract.Result, bool, error) {
					observations++
					if !canceled || ctx.Err() != nil || handle != dir || fw.closed != 0 {
						t.Fatalf("unexpected re-observation: canceled=%t ctx=%v handle=%q", canceled, ctx.Err(), handle)
					}
					return contract.Result{ExitCode: 7, Stdout: "example-secret"}, true, nil
				},
				release: func(ctx context.Context, handle string) error {
					releases++
					events, err := st.Events(ctx, runID)
					want := contract.EventResult
					if canceled {
						want = contract.EventJobResult
					}
					if err != nil || len(events) != 4 || events[3].Kind != want || events[3].Result.Stdout != "[REDACTED]" ||
						handle != dir || fw.closed != 0 {
						t.Fatalf("capture released before durable result: %+v %v", events, err)
					}
					return nil
				},
			}
			spec := baseSpec()
			result, err := Run(ctx, Dependencies{
				Store: st,
				Environment: envFn(func(_ context.Context, spec contract.WorkerSpec) (contract.Worker, error) {
					runID = spec.RunID
					return w, nil
				}),
				Model: modelFn(func(_ context.Context, in contract.Input) (contract.Decision, error) {
					requests++
					if requests == 1 {
						return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "quick", Command: contract.Command{Shell: "fixture"}}}}, nil
					}
					if canceled || requests != 2 || len(in.History) != 1 || len(in.JobUpdates) != 0 ||
						in.History[0].Result.Stdout != "[REDACTED]" || in.History[0].Result.CompletedCapture != "" ||
						in.History[0].Result.JobDirectory != "" {
						t.Fatalf("foreground result changed history: %+v", in)
					}
					return contract.Decision{Tokens: 10, Report: "done"}, nil
				}),
			}, spec)
			wantObservations, wantRequests := 0, 2
			if canceled {
				wantObservations, wantRequests = 1, 1
			}
			if (err != nil) != canceled || !result.Finalized || fw.closed != 1 || releases != 1 ||
				observations != wantObservations || requests != wantRequests || len(result.EvidenceIDs) != 1 {
				t.Fatalf("foreground lifecycle: %+v err=%v observations=%d releases=%d requests=%d", result, err, observations, releases, requests)
			}
			events, err := st.Events(context.Background(), runID)
			if err != nil {
				t.Fatal(err)
			}
			results := 0
			for _, e := range events {
				if e.Kind == contract.EventResult || e.Kind == contract.EventJobResult {
					results++
				}
			}
			if results != 1 || events[4].Kind != contract.EventJobReleased {
				t.Fatalf("duplicate result or missing release: %+v", events)
			}
		})
	}
}

func TestEncodedHostOnlySecretCannotEnterShellCommand(t *testing.T) {
	spec := baseSpec()
	spec.Secrets = []string{"fixture/key"}
	w := &fakeWorker{}
	st := &fakeStore{}
	result, err := Run(context.Background(), deps(w, st, func(context.Context, contract.Input) (contract.Decision, error) {
		return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "encoded", Command: contract.Command{Shell: "printf fixture%2Fkey"}}}}, nil
	}), spec)
	if err == nil || err.Error() != "model command contains a host-only secret" || w.calls != 0 || !result.Finalized {
		t.Fatalf("encoded host-only credential reached worker: %+v %v", result, err)
	}
	for _, e := range st.events {
		if e.Kind == contract.EventCommand || e.Kind == contract.EventResult {
			t.Fatalf("rejected command was recorded as issued: %+v", e)
		}
	}
}

func TestDefinitiveCaptureFailurePublishedBeforeNextModelTurn(t *testing.T) {
	st := &fakeStore{}
	fw := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
		if c.Shell == "start" {
			return contract.Result{Running: true, ExitCode: -1, JobDirectory: "/tmp/failed-capture"}, nil
		}
		return contract.Result{ExitCode: 0}, nil
	}}
	observations, requests := 0, 0
	w := collectingWorker{fakeWorker: fw,
		observe: func(_ context.Context, dir string) (contract.Result, bool, error) {
			observations++
			if dir != "/tmp/failed-capture" || fw.closed != 0 {
				t.Fatal("wrong capture or observation after cleanup")
			}
			if observations == 1 {
				return contract.Result{ExitCode: -1}, false, errors.New("transient transport error")
			}
			if observations != 2 {
				t.Fatal("definitive capture failure re-observed")
			}
			return contract.Result{ExitCode: 9, Duration: 2 * time.Second, Stdout: "unsanitized fixture"}, true, errors.New("worker output capture failed")
		},
		release: func(context.Context, string) error {
			t.Fatal("failed capture must remain for owner cleanup")
			return nil
		},
	}
	spec := baseSpec()
	spec.MaxIterations = 4
	result, err := Run(context.Background(), Dependencies{
		Store:       st,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Model: modelFn(func(_ context.Context, in contract.Input) (contract.Decision, error) {
			requests++
			switch requests {
			case 1:
				return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: "failed-job", Command: contract.Command{Shell: "start"}}}}, nil
			case 2:
				if len(in.JobUpdates) != 0 {
					t.Fatalf("transient observation error wrongly finalized job: %+v", in.JobUpdates)
				}
			case 3, 4:
				if len(in.JobUpdates) != 1 {
					t.Fatalf("expected exactly one prompt failure update: %+v", in.JobUpdates)
				}
				event := in.JobUpdates[0].Event
				if event.Kind != contract.EventJobResult || event.ToolCallID != "failed-job" || event.Result.ExitCode != 9 || event.Result.Duration != 2*time.Second ||
					event.Result.Stdout != "" || event.Result.Stderr != "" || !strings.Contains(event.Message, "capture failed") {
					t.Fatalf("capture failure update lost known status or included partial output: %+v", event)
				}
				durable := false
				for _, e := range st.events {
					if e.Kind == contract.EventJobResult && e.Result.EvidenceID == event.Result.EvidenceID {
						durable = true
					}
				}
				if !durable || fw.closed != 0 {
					t.Fatal("failure update not durably recorded before model use")
				}
				if requests == 4 {
					return contract.Decision{Tokens: 10, Report: "done"}, nil
				}
			default:
				t.Fatal("unexpected model request")
			}
			return contract.Decision{Tokens: 10, Calls: []contract.CommandCall{{ID: fmt.Sprintf("continue-%d", requests), Command: contract.Command{Shell: "true"}}}}, nil
		}),
	}, spec)
	if err != nil || !result.Finalized || fw.closed != 1 || requests != 4 || observations != 2 {
		t.Fatalf("capture failure lifecycle: %+v err=%v requests=%d observations=%d closed=%d", result, err, requests, observations, fw.closed)
	}
	results := 0
	for _, e := range st.events {
		if e.Kind == contract.EventJobResult {
			results++
		}
	}
	if results != 1 {
		t.Fatalf("expected one durable terminal failure, got %d", results)
	}
}
