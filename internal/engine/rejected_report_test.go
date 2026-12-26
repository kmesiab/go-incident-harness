package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/model"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

// Exercise the actual adapter, engine retry boundary and SQLite store: the
// rejected report is evidence, never accepted or forwarded as model feedback.
func TestRejectedFinalTextRedactedAndBoundedInSQLite(t *testing.T) {
	const fixture = "synthetic-report-secret"
	const prefix = "rejected report fixture"
	const tail = "tail-not-stored"
	diagnostic := prefix + " " + fixture + "\n" + strings.Repeat("x", maxDiagnosticBytes+1) + tail
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(string(body["messages"]), fixture) || strings.Contains(string(body["messages"]), prefix) ||
			strings.Contains(string(body["messages"]), tail) {
			t.Error("rejected assistant text forwarded to model")
		}
		finish, content := "stop", "accepted report"
		if requests.Add(1) == 1 {
			finish, content = "unexpected-finish", diagnostic
		} else if !strings.Contains(string(body["messages"]), "Previous model response did not follow the decision protocol.") {
			t.Error("expected generic protocol feedback")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"content": content}}},
			"usage":   map[string]int{"total_tokens": 7},
		})
	}))
	defer server.Close()
	client, err := model.New(model.Config{Endpoint: server.URL + "/v1", Model: "fixture-model", APIKey: "fixture-key", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.New(filepath.Join(t.TempDir(), "run.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w := &fakeWorker{}
	spec := baseSpec()
	spec.Timeout = 10 * time.Second
	spec.Secrets = []string{fixture}
	result, err := Run(context.Background(), Dependencies{
		Store: db, Model: client,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
	}, spec)
	if err != nil || !result.Finalized || result.Status != contract.StatusComplete || result.Report != "accepted report" ||
		result.Iterations != 2 || result.Tokens != 14 || requests.Load() != 2 || w.calls != 0 || w.closed != 1 {
		t.Fatalf("unexpected recovery: %+v err=%v requests=%d", result, err, requests.Load())
	}
	events, err := db.Events(context.Background(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[2].Kind != contract.EventProtocolRejected || events[3].Kind != contract.EventReport {
		t.Fatalf("wrong durable evidence sequence: %v", len(events))
	}
	message := events[2].Message
	if !strings.Contains(message, "finish_reason_other") || !strings.Contains(message, "Rejected response detail (redacted): "+prefix+" "+redacted) ||
		len(message) > maxDiagnosticBytes || strings.Contains(message, fixture) || strings.Contains(message, tail) {
		t.Fatalf("diagnostic not preserved/redacted/bounded: length=%d prefix-present=%t", len(message), strings.Contains(message, prefix+" "+redacted))
	}
}
