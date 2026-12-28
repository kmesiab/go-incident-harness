package engine_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	if d, err := testClient(t, server.URL).Decide(ctx, c.Input{}); err != context.Canceled || d.Unmetered != 1 || d.Tokens != 0 {
		t.Fatalf("%+v %v", d, err)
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
