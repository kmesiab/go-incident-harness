package engine_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestAuthorizationAndBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"step","function":{"name":"command","arguments":"{\"shell\":\"pwd\"}"}}]}}],"usage":{"total_tokens":5}}`)
	}))
	defer server.Close()
	client, err := model.New(model.Config{Endpoint: server.URL + "/chat", Model: "test", APIKey: "fixture", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.New(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deps := engine.Dependencies{Model: client, Environment: denied{}, Store: db, Sentinel: engine.Sentinel{Mode: c.SentinelPrompt}}
	worker := c.WorkerSpec{MaxOutputBytes: c.DefaultOutputBytes}
	worker.Workspace = c.WorkerWorkspace
	for _, limit := range []int{4, 5} {
		spec := engine.Spec{Worker: worker, Task: "test", Instructions: "inspect", Timeout: time.Minute, MaxIterations: 2, MaxTokens: limit}
		result, err := engine.Run(t.Context(), deps, spec)
		if err == nil || result.Status != c.StatusBudgetExhausted || result.Tokens != 5 || !result.Finalized {
			t.Fatalf("%+v %v", result, err)
		}
		events, err := db.Events(t.Context(), result.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if limit == 4 && len(events) != 2 {
			t.Fatal("accepted over-budget command")
		}
		if limit == 5 && (len(events) != 5 || events[3].Message != "denied" || events[4].Result.ExitCode != 126) {
			t.Fatalf("missing denial: %+v", events)
		}
		if err = db.Append(t.Context(), events[0]); err == nil {
			t.Fatal("duplicate start accepted")
		}
	}
}
