package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/model"
)

// The actual provider adapter reports usage and commands; only the engine
// applies the optional cumulative budget before acting on the response.
func TestHTTPBudgetEnforcedBeforeCommandExecution(t *testing.T) {
	for _, tc := range []struct {
		name    string
		usage   string
		tokens  int
		status  contract.RunStatus
		message string
	}{
		{"over budget", `,"usage":{"total_tokens":101}`, 101, contract.StatusBudgetExhausted, "provider exceeded remaining token allowance"},
		{"missing usage", "", 0, contract.StatusIncomplete, "provider did not report positive token usage"},
		{"zero usage", `,"usage":{"total_tokens":0}`, 0, contract.StatusIncomplete, "provider did not report positive token usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("invalid provider request: %v", err)
					return
				}
				for _, field := range []string{"max_tokens", "max_completion_tokens"} {
					if _, ok := body[field]; ok {
						t.Errorf("harness injected provider cap %s", field)
					}
				}
				requests.Add(1)
				fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"command","arguments":"{\"shell\":\"true\"}"}}]}}]`+tc.usage+"}")
			}))
			defer server.Close()
			m, err := model.New(model.Config{Endpoint: server.URL + "/v1", Model: "fixture-model", APIKey: "fixture-key", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			w := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
				t.Error("command must not execute after budget or usage rejection")
				return contract.Result{}, nil
			}}
			store := &fakeStore{}
			result, err := Run(context.Background(), Dependencies{
				Model:       m,
				Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
				Store:       store,
			}, baseSpec())
			if err == nil || !strings.Contains(err.Error(), tc.message) || result.Status != tc.status || result.Tokens != tc.tokens || result.Iterations != 1 || !result.Finalized ||
				w.calls != 0 || requests.Load() != 1 || store.final.Tokens != tc.tokens || store.final.Status != tc.status {
				t.Fatalf("result=%+v error=%v commands=%d requests=%d final=%+v", result, err, w.calls, requests.Load(), store.final)
			}
		})
	}
}

// A local request construction defect must never be retried as a malformed
// provider response, even when the cumulative token limit is disabled.
func TestLocalModelInputErrorStopsBeforeProviderRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		t.Error("invalid local input reached provider")
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer server.Close()
	client, err := model.New(model.Config{Endpoint: server.URL + "/v1", Model: "fixture-model", APIKey: "fixture-key", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	decisions := 0
	model := modelFn(func(ctx context.Context, in contract.Input) (contract.Decision, error) {
		decisions++
		// Simulate an invalid harness history boundary with no matching
		// completed exchange. The real adapter rejects it before encoding.
		in.JobUpdates = []contract.JobUpdate{{AfterExchange: 1}}
		return client.Decide(ctx, in)
	})
	worker := &fakeWorker{}
	store := &fakeStore{}
	spec := baseSpec()
	spec.MaxTokens = 0
	result, err := Run(context.Background(), deps(worker, store, model), spec)
	if err == nil || !strings.Contains(err.Error(), "invalid local model request: invalid_input") ||
		result.Status != contract.StatusIncomplete || !result.Finalized || result.Iterations != 1 ||
		decisions != 1 || requests.Load() != 0 || worker.calls != 0 || worker.closed != 1 || store.finalCalls != 1 || len(store.events) != 2 {
		t.Fatalf("local error retried or misclassified: result=%+v err=%v decisions=%d requests=%d worker=%+v events=%+v", result, err, decisions, requests.Load(), worker, store.events)
	}
}
