package engine_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/engine"
	"github.com/kmesiab/go-incident-harness/internal/model"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

// Execution is forbidden in both cases. Calling Exec on a nil embedded worker fails the test.
type denied struct{ c.Worker }

func (w denied) Provision(context.Context, c.WorkerSpec) (c.Worker, error) { return w, nil }
func (denied) Inventory(context.Context) (c.Inventory, error)              { return c.Inventory{}, nil }
func (denied) Close() error                                                { return nil }

func testClient(t *testing.T, url string) *model.Client {
	t.Helper()
	client, err := model.New(model.Config{Endpoint: url + "/chat", Model: "test", APIKey: "fixture", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestCanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-release
	}))
	defer server.Close()
	defer close(release)
	if d, err := testClient(t, server.URL).Decide(ctx, c.Input{}); err != context.Canceled || d.Unmetered != 1 || d.Uncosted != 1 || d.Tokens != 0 || d.Cost != "" {
		t.Fatalf("%+v %v", d, err)
	}
}

type execOK struct{ c.Worker }

func (w execOK) Provision(context.Context, c.WorkerSpec) (c.Worker, error) { return w, nil }
func (execOK) Inventory(context.Context) (c.Inventory, error) {
	return c.Inventory{Workspace: "/workspace"}, nil
}
func (execOK) Exec(context.Context, c.Command) (c.Result, error) {
	return c.Result{ExitCode: 0, Stdout: "ok"}, nil
}
func (execOK) Close() error { return nil }

type recordingModel struct {
	c.Model
	ids []string
}

func (m *recordingModel) Decide(ctx context.Context, in c.Input) (c.Decision, error) {
	m.ids = append(m.ids, in.RunID)
	return m.Model.Decide(ctx, in)
}

func TestRecordsProviderCost(t *testing.T) {
	var turn atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch turn.Add(1) {
		case 1:
			fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"a","function":{"name":"command","arguments":"{\"shell\":\"pwd\"}"}},{"type":"function","id":"b","function":{"name":"command","arguments":"{\"shell\":\"ls\"}"}}]}}],"usage":{"total_tokens":5,"cost":0.1,"prompt_tokens_details":{"cached_tokens":3}}}`)
		case 2:
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":2,"cost":0.2,"prompt_tokens_details":{"cached_tokens":0}}}`)
		default:
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"free"}}],"usage":{"total_tokens":1,"cost":0}}`)
		}
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	model := &recordingModel{Model: testClient(t, server.URL)}
	deps := engine.Dependencies{Model: model, Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 3}

	result, err := engine.Run(t.Context(), deps, spec)
	if err != nil || result.Status != c.StatusComplete || result.Report != "done" || result.Tokens != 7 || result.Cost != "0.3" || result.Uncosted != 0 || result.CachedTokens != 3 || result.CacheUsageResponses != 2 {
		t.Fatalf("%+v %v", result, err)
	}
	stored, err := db.Get(t.Context(), result.RunID)
	if err != nil || stored.CachedTokens != 3 || stored.CacheUsageResponses != 2 || len(model.ids) != 2 || model.ids[0] != result.RunID || model.ids[1] != result.RunID {
		t.Fatalf("stored=%+v ids=%v err=%v", stored, model.ids, err)
	}
	events, err := db.Events(t.Context(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var commands, reports int
	for _, e := range events {
		switch e.Kind {
		case c.EventCommand:
			commands++
			if commands == 1 && (e.Tokens != 5 || e.Cost != "0.1") {
				t.Fatalf("first command: %+v", e)
			}
			if commands == 2 && (e.Tokens != 0 || e.Cost != "") {
				t.Fatalf("second command counted twice: %+v", e)
			}
		case c.EventReport:
			reports++
			if e.Cost != "0.2" || e.Tokens != 2 {
				t.Fatalf("report: %+v", e)
			}
		}
	}
	if commands != 2 || reports != 1 {
		t.Fatalf("commands=%d reports=%d events=%+v", commands, reports, events)
	}

	free, err := engine.Run(t.Context(), deps, spec)
	if err != nil || free.Cost != "0" || free.Uncosted != 0 || free.Report != "free" || free.CacheUsageResponses != 0 || len(model.ids) != 3 || model.ids[2] != free.RunID || free.RunID == result.RunID {
		t.Fatalf("free model: %+v %v", free, err)
	}
}

func TestMissingCostIsIncomplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":4}}`)
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 2}
	result, err := engine.Run(t.Context(), deps, spec)
	if err != nil || result.Report != "done" || result.Cost != "0" || result.Uncosted != 1 || result.Tokens != 4 {
		t.Fatalf("%+v %v", result, err)
	}
	events, err := db.Events(t.Context(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if events[len(events)-1].Kind != c.EventReport || events[len(events)-1].Cost != "" || events[len(events)-1].Tokens != 4 {
		t.Fatalf("%+v", events[len(events)-1])
	}
}

func TestAuthorizationAndBudget(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"step","function":{"name":"command","arguments":"{\"shell\":\"pwd\"}"}}]}}],"usage":{"total_tokens":5}}`)
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: denied{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelPrompt}}
	for _, tc := range []struct{ limit, iterations int }{{0, 1}, {4, 2}, {5, 2}} {
		spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: tc.iterations, MaxTokens: tc.limit}
		result, err := engine.Run(t.Context(), deps, spec)
		if err == nil || result.Status != c.StatusBudgetExhausted || result.Tokens != 5 || !result.Finalized {
			t.Fatalf("%+v %v", result, err)
		}
		events, err := db.Events(t.Context(), result.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if tc.limit == 4 && len(events) != 2 {
			t.Fatal("accepted over-budget command")
		}
		if tc.limit == 0 && (result.Unmetered != 1 || calls.Load() != 2) {
			t.Fatal(result)
		}
		if tc.limit != 4 && (len(events) != 5 || events[3].Message != "denied" || events[4].Result.ExitCode != 126) {
			t.Fatalf("missing denial: %+v", events)
		}
		if err = db.Append(t.Context(), events[0]); err == nil {
			t.Fatal("duplicate start accepted")
		}
	}
}

func TestContinuesAfterModelRequestFailure(t *testing.T) {
	var n atomic.Int32
	var laterBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijack")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		body, _ := io.ReadAll(r.Body)
		laterBody.Store(string(body))
		if n.Load() == 3 {
			fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"step","function":{"name":"command","arguments":"{\"command\":\"pwd\"}"}}]}}],"usage":{"total_tokens":5,"cost":0}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":2,"cost":0}}`)
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 6}
	result, err := engine.Run(t.Context(), deps, spec)
	if err != nil || result.Status != c.StatusComplete || !strings.HasPrefix(result.Report, "done") {
		t.Fatalf("%+v %v calls=%d", result, err, n.Load())
	}
	if !strings.Contains(result.Report, "model request failed:") {
		t.Fatalf("completed report omitted the underlying cause: %q", result.Report)
	}
	stored, err := db.Get(t.Context(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored.Report, "model request failed:") {
		t.Fatalf("stored report omitted the underlying cause: %q", stored.Report)
	}
	events, err := db.Events(t.Context(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var ran bool
	for _, e := range events {
		if e.Kind == c.EventCommand && e.Command != nil && e.Command.Shell == "pwd" {
			ran = true
		}
		if e.Kind == c.EventProtocolRejected {
			t.Fatalf("command rejected: %+v", e)
		}
	}
	if !ran {
		t.Fatalf("command never reached the terminal: %+v", events)
	}
	if body, _ := laterBody.Load().(string); strings.Contains(body, "model request failed") {
		t.Fatal("failure cause was fed back to the model")
	}
}

func TestRetryPreservesProtocolFeedback(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"choices":[]}`)
		case 2:
			http.Error(w, "provider detail", http.StatusServiceUnavailable)
		default:
			if !strings.Contains(string(body), "Previous tool call error") || strings.Contains(string(body), "provider detail") {
				t.Error("retry lost protocol feedback or included a provider error")
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`)
		}
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: denied{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 2}
	result, err := engine.Run(t.Context(), deps, spec)
	if err != nil || calls.Load() != 3 || result.Iterations != 2 || !strings.Contains(result.Report, "provider detail") {
		t.Fatalf("%+v %v calls=%d", result, err, calls.Load())
	}
}

func TestIncompleteReportKeepsModelRequestCause(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: 2 * time.Second, MaxIterations: 1}
	// Failed requests are retried without using the single iteration, so only the timeout ends the run.
	result, err := engine.Run(t.Context(), deps, spec)
	if err == nil || result.Status != c.StatusIncomplete || !result.Finalized || result.Iterations != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if !strings.Contains(result.Report, "model request failed:") {
		t.Fatalf("saved report omitted the underlying cause: %q", result.Report)
	}
}

func TestBudgetedProviderErrorRecordsUsageWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"error":{"code":503,"message":"busy"},"usage":{"total_tokens":7,"cost":0.1}}`)
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: denied{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 2, MaxTokens: 1000}
	result, err := engine.Run(t.Context(), deps, spec)
	if err == nil || calls.Load() != 1 || result.Tokens != 7 || result.Cost != "0.1" || !strings.Contains(result.Report, "busy") {
		t.Fatalf("%+v %v calls=%d", result, err, calls.Load())
	}
}

func TestTokenBudgetStopsOnUnconfirmedFailure(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 5, MaxTokens: 1000}
	result, err := engine.Run(t.Context(), deps, spec)
	if err == nil || n.Load() != 1 || result.Status == c.StatusComplete {
		t.Fatalf("budgeted run sent %d requests after a dropped connection: %+v %v", n.Load(), result, err)
	}
}

func TestRecordsReasoningWithoutSendingItBack(t *testing.T) {
	var n atomic.Int32
	var second atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"reasoning":"check the cwd first","tool_calls":[{"type":"function","id":"a","function":{"name":"command","arguments":"{\"shell\":\"pwd\"}"}}]}}],"usage":{"total_tokens":5,"cost":0}}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		second.Store(string(body))
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":2,"cost":0}}`)
	}))
	defer server.Close()
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: testClient(t, server.URL), Environment: execOK{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelAuto}}
	spec := engine.Spec{Worker: c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 4}
	result, err := engine.Run(t.Context(), deps, spec)
	if err != nil || result.Status != c.StatusComplete {
		t.Fatalf("%+v %v", result, err)
	}
	events, err := db.Events(t.Context(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var reasoning []c.Event
	for _, e := range events {
		if e.Kind == c.EventReasoning {
			reasoning = append(reasoning, e)
		}
	}
	if len(reasoning) != 1 || reasoning[0].Message != "check the cwd first" || reasoning[0].Batch != 1 {
		t.Fatalf("reasoning events: %+v", reasoning)
	}
	if body, _ := second.Load().(string); body == "" || strings.Contains(body, "check the cwd first") {
		t.Fatalf("reasoning was sent back to the model: %s", body)
	}
}
