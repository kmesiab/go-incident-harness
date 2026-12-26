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

// Exercise the actual HTTP client and engine together, without a paid model.
func TestNativeMultiCallHTTPThroughEngine(t *testing.T) {
	var requests atomic.Int32
	ids := []string{"functions.command:0", "functions.command:1", "functions.command:2"}
	shells := []string{"ls -la /app", "cat /app/main.cpp", "gdb -q -batch ./release"}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Parallel bool `json:"parallel_tool_calls"`
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
				ToolCalls  []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Parallel {
			t.Error("native tool calls not enabled")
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
		if len(body.Messages) != 6 || body.Messages[2].Role != "assistant" || len(body.Messages[2].ToolCalls) != len(ids) {
			t.Error("missing native assistant batch and tool results")
		} else {
			for i, id := range ids {
				result := body.Messages[3+i]
				if body.Messages[2].ToolCalls[i].ID != id || result.Role != "tool" || result.ToolCallID != id || !strings.Contains(result.Content, "result-"+id) {
					t.Errorf("call/result %d mismatch: %+v", i, result)
				}
			}
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":5}}`)
	}))
	defer s.Close()
	client, err := model.New(model.Config{Endpoint: s.URL + "/v1", Model: "test-model", APIKey: "local-test", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	w := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
		commands = append(commands, c.Shell)
		return contract.Result{Stdout: "result-" + ids[len(commands)-1]}, nil
	}}
	store := &fakeStore{}
	r, err := Run(context.Background(), Dependencies{
		Model:       client,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Store:       store,
	}, baseSpec())
	if err != nil || r.Status != contract.StatusComplete || r.Iterations != 2 || r.Tokens != 15 || len(r.EvidenceIDs) != 3 || requests.Load() != 2 || fmt.Sprint(commands) != fmt.Sprint(shells) {
		t.Fatalf("result=%+v err=%v commands=%v requests=%d", r, err, commands, requests.Load())
	}
}
