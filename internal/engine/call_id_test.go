package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/model"
)

func TestNativeCallIDsNormalizedOnceAcrossAuditAndHistory(t *testing.T) {
	const secret = "example-secret"
	ids := []string{"", "provider-" + secret, "call_1_1", "call_1_2"}
	wantIDs := []string{"call_1_1_", "call_1_2_", "call_1_1", "call_1_2"}
	shells := []string{"echo " + secret, "printf denied", "printf third", "printf fourth"}
	wantShells := []string{"echo [REDACTED]", shells[1], shells[2], shells[3]}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(string(raw), secret) {
			t.Error("worker secret appeared in model request")
		}
		if requests.Add(1) == 1 {
			calls := make([]map[string]any, len(ids))
			for i, id := range ids {
				args, _ := json.Marshal(map[string]string{"shell": shells[i]})
				calls[i] = map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "command", "arguments": string(args)}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"tool_calls": calls}}}, "usage": map[string]int{"total_tokens": 10}})
			return
		}
		var body struct {
			Messages []struct {
				Role       string `json:"role"`
				ToolCallID string `json:"tool_call_id"`
				Content    string `json:"content"`
				ToolCalls  []struct {
					ID       string `json:"id"`
					Function struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || len(body.Messages) != 3+len(ids) {
			t.Errorf("invalid history: %v, messages=%d", err, len(body.Messages))
			return
		}
		assistant := body.Messages[2]
		if assistant.Role != "assistant" || len(assistant.ToolCalls) != len(ids) {
			t.Error("missing native assistant calls")
			return
		}
		for i, id := range wantIDs {
			call := assistant.ToolCalls[i]
			tool := body.Messages[3+i]
			var args map[string]string
			var result contract.Result
			if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil || args["shell"] != wantShells[i] || call.ID != id {
				t.Errorf("call mismatch %d: %+v, %v", i, call, err)
			}
			if err := json.Unmarshal([]byte(tool.Content), &result); err != nil || tool.Role != "tool" || tool.ToolCallID != id || (i < 2 && result.ExitCode != 126) {
				t.Errorf("tool mismatch %d: %+v, %v", i, tool, err)
			}
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":5}}`)
	}))
	defer server.Close()
	m, err := model.New(model.Config{Endpoint: server.URL + "/v1", Model: "fixture", APIKey: "fixture-model-key", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	var executed []string
	w := &fakeWorker{execFn: func(_ context.Context, cmd contract.Command) (contract.Result, error) {
		executed = append(executed, cmd.Shell)
		return contract.Result{Stdout: "ok"}, nil
	}}
	var approved []string
	store := &fakeStore{}
	result, err := Run(context.Background(), Dependencies{
		Model:       m,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Store:       store,
		Sentinel: Sentinel{Mode: contract.SentinelPrompt, Approve: func(_ context.Context, cmd, _ contract.Command) bool {
			approved = append(approved, cmd.Shell)
			return cmd.Shell != shells[1]
		}},
	}, baseSpec())
	if err != nil || result.Status != contract.StatusComplete || requests.Load() != 2 || !reflect.DeepEqual(executed, []string{shells[2], shells[3]}) || !reflect.DeepEqual(approved, shells[1:]) {
		t.Fatalf("run=%+v error=%v calls=%d executed=%v approved=%v", result, err, requests.Load(), executed, approved)
	}
	var commands, results, approvals int
	for _, event := range store.events {
		switch event.Kind {
		case contract.EventCommand:
			if commands >= len(ids) || event.Command == nil || event.Command.Shell != wantShells[commands] || event.Command.CWD != contract.WorkerWorkspace || event.Batch != 1 || event.ToolCallID != wantIDs[commands] {
				t.Fatalf("incorrect command event: %+v", event)
			}
			commands++
		case contract.EventCommandApproval:
			if approvals >= len(ids) || event.Batch != 1 || event.ToolCallID != wantIDs[approvals] {
				t.Fatalf("incorrect approval: %+v", event)
			}
			approvals++
		case contract.EventResult:
			if results >= len(ids) || event.Command == nil || event.Command.Shell != wantShells[results] || event.Command.CWD != contract.WorkerWorkspace || event.Batch != 1 || event.ToolCallID != wantIDs[results] {
				t.Fatalf("incorrect result event: %+v", event)
			}
			results++
		}
	}
	if commands != len(ids) || results != len(ids) || approvals != len(ids) {
		t.Fatalf("audit counts: command=%d result=%d approval=%d", commands, results, approvals)
	}
	assertNoPersistedSecrets(t, store, secret)
}

func TestDuplicateSafeCallIDsRejectedBeforeAnyCommand(t *testing.T) {
	w := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		t.Error("ambiguous batch executed")
		return contract.Result{}, nil
	}}
	store := &fakeStore{}
	result, err := Run(context.Background(), deps(w, store, func(context.Context, contract.Input) (contract.Decision, error) {
		return contract.Decision{Tokens: 5, Calls: []contract.CommandCall{
			{ID: "duplicate", Command: contract.Command{Shell: "true"}},
			{ID: "duplicate", Command: contract.Command{Shell: "false"}},
		}}, nil
	}), baseSpec())
	if err == nil || err.Error() != "duplicate tool call ID" || result.Status != contract.StatusIncomplete || !result.Finalized || result.Tokens != 5 || w.calls != 0 {
		t.Fatalf("result=%+v error=%v calls=%d", result, err, w.calls)
	}
	for _, event := range store.events {
		if event.Kind == contract.EventCommand || event.Kind == contract.EventResult {
			t.Fatalf("ambiguous batch was recorded as execution: %+v", event)
		}
	}
}

func TestInterruptedCommandPreservesIntentWithoutInventingResult(t *testing.T) {
	w := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{}, errors.New("terminal transport failed")
	}}
	store := &fakeStore{}
	result, err := Run(context.Background(), deps(w, store, func(context.Context, contract.Input) (contract.Decision, error) {
		return contract.Decision{Tokens: 5, Calls: []contract.CommandCall{
			{ID: "interrupted", Command: contract.Command{Shell: "echo example-secret"}},
		}}, nil
	}), baseSpec())
	if err == nil || result.Status != contract.StatusIncomplete || !result.Finalized || w.calls != 1 {
		t.Fatalf("result=%+v error=%v calls=%d", result, err, w.calls)
	}
	intents := 0
	for _, event := range store.events {
		if event.Kind == contract.EventResult {
			t.Fatalf("invented result: %+v", event)
		}
		if event.Kind == contract.EventCommand {
			intents++
			if event.Command == nil || event.ToolCallID != "interrupted" || event.Command.Shell != "echo [REDACTED]" {
				t.Fatalf("incorrect intent: %+v", event)
			}
		}
	}
	if intents != 1 {
		t.Fatalf("intents=%d", intents)
	}
	assertNoPersistedSecrets(t, store, "example-secret")
}
