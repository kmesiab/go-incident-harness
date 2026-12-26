package engine

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

func TestRunRecordSanitizesNestedEventAtBoundary(t *testing.T) {
	const secret = "synthetic-private-value"
	store := &fakeStore{}
	record := runRecord{store: store, id: "run-test", redactor: newRedactor([]string{secret}, nil, nil), outputLimit: 1024}
	raw := contract.Event{
		Kind: contract.EventResult, Task: "inspect " + secret, Message: "{\"password\":\"" + secret + "\"}",
		Batch: 7, Tokens: 11, ToolCallID: "native-1",
		Inventory: &contract.Inventory{Environment: "env " + secret, Tools: map[string]string{"git": "/usr/bin/git", secret: secret}, Revisions: map[string]string{"repo": secret}, Access: []string{secret}},
		Command:   &contract.Command{Shell: "echo " + secret, CWD: "/workspace/" + secret},
		Result:    &contract.Result{Stdout: secret, Stderr: "Authorization: Basic ZmFrZQ==", JobDirectory: "/tmp/" + secret, EvidenceID: record.nextEvidenceID(), EvidenceAlias: "E1", PID: 123, ExitCode: -1, Running: true},
	}
	got, err := record.emit(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	assertNoPersistedSecrets(t, store, secret, "ZmFrZQ==")
	if got.RunID != "run-test" || got.Sequence != 1 || got.At.IsZero() || got.Batch != 7 || got.ToolCallID != "native-1" || got.Tokens != 11 || got.Inventory.Tools["git"] != "/usr/bin/git" ||
		got.Result.EvidenceID != "run-test-000001" || got.Result.EvidenceAlias != "E1" || got.Result.PID != 123 || !got.Result.Running || got.Result.ExitCode != -1 {
		t.Fatalf("metadata corrupted: %+v", got)
	}
	if !strings.Contains(raw.Command.Shell, secret) || raw.Result.Stdout != secret || raw.Inventory.Tools[secret] != secret {
		t.Fatal("raw event was mutated")
	}
}

func TestRunMetadataRedactedOnDurableStartedEvent(t *testing.T) {
	const secret = "fixture-private-metadata"
	digest := strings.Repeat("a", 64)
	metadata := contract.RunMetadata{
		ModelID: "example/" + secret, OperatorInstructionsSHA256: digest,
		Timeout: baseSpec().Timeout, MaxIterations: baseSpec().MaxIterations, MaxTokens: baseSpec().MaxTokens, MaxOutputBytes: baseSpec().Worker.MaxOutputBytes,
		ConfiguredImage: "registry.example/" + secret,
		Repositories:    []contract.ConfiguredRevision{{Name: "repo-" + secret, Revision: secret}, {Name: "ordinary", Revision: "main"}},
	}
	st := &fakeStore{}
	spec := baseSpec()
	spec.Secrets = []string{secret}
	spec.Metadata = &metadata
	result, err := Run(context.Background(), deps(&fakeWorker{}, st, func(context.Context, contract.Input) (contract.Decision, error) {
		return contract.Decision{Tokens: 1, Report: "done"}, nil
	}), spec)
	if err != nil || !result.Finalized {
		t.Fatalf("unexpected run: %v", err)
	}
	if len(st.events) == 0 || st.events[0].Kind != contract.EventStarted || st.events[0].Metadata == nil {
		t.Fatal("metadata absent from started event")
	}
	got := st.events[0].Metadata
	if got.ModelID != "example/"+redacted || got.ConfiguredImage != "registry.example/"+redacted ||
		got.Repositories[0].Name != "repo-"+redacted || got.Repositories[0].Revision != redacted ||
		got.Repositories[1].Name != "ordinary" || got.Repositories[1].Revision != "main" ||
		got.OperatorInstructionsSHA256 != digest || got.Timeout != metadata.Timeout || got.MaxIterations != metadata.MaxIterations || got.MaxTokens != metadata.MaxTokens || got.MaxOutputBytes != metadata.MaxOutputBytes {
		t.Fatal("redaction corrupted launch provenance")
	}
	if metadata.Repositories[0].Revision != secret || metadata.ModelID != "example/"+secret {
		t.Fatal("caller metadata mutated")
	}
	assertNoPersistedSecrets(t, st, secret)
}

func TestResultReusesCommittedCommandWithoutSecondRedaction(t *testing.T) {
	// This fabricated value contains the replacement marker itself. A second
	// redaction would change the already-sanitized command again.
	store := &fakeStore{}
	record := runRecord{store: store, id: "fixture-run", redactor: newRedactor([]string{"REDACTED"}, nil, nil), outputLimit: 1024}
	intent, err := record.emit(context.Background(), contract.Event{
		Kind: contract.EventCommand, Batch: 1, ToolCallID: "one", Command: &contract.Command{Shell: "echo REDACTED", CWD: "/workspace"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.redactor.text(intent.Command.Shell) == intent.Command.Shell {
		t.Fatal("fixture would not detect repeated redaction")
	}
	result, err := record.emitResult(context.Background(), intent, contract.Result{Stdout: "observed"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Command == nil || *result.Command != *intent.Command || result.Batch != intent.Batch || result.ToolCallID != intent.ToolCallID ||
		result.Result.Stdout != "observed" || len(store.events) != 2 || *store.events[1].Command != *store.events[0].Command {
		t.Fatalf("result did not reuse the exact intent: %+v", result)
	}
}

// Test the actual SQLite transaction and sequence check: an insert rejected
// by a database trigger must not consume the next committed sequence.
func TestRecordSequenceAdvancesOnlyAfterSQLiteAppend(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "events.db")
	st, err := store.New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER reject_inventory BEFORE INSERT ON events WHEN NEW.kind = 'inventory' BEGIN SELECT RAISE(ABORT, 'fixture rejected insert'); END;`); err != nil {
		t.Fatal(err)
	}
	record := runRecord{store: st, id: "sqlite-sequence", outputLimit: 1024}
	if _, err := record.emit(ctx, contract.Event{Kind: contract.EventStarted}); err != nil {
		t.Fatal(err)
	}
	failed, err := record.emit(ctx, contract.Event{Kind: contract.EventInventory, Inventory: &contract.Inventory{Environment: "test worker"}})
	if err == nil || failed.Sequence != 2 || record.sequence != 1 || !record.appendUncertain {
		t.Fatalf("failed append advanced sequence or was assumed uncommitted: event=%+v sequence=%d unknown=%t err=%v", failed, record.sequence, record.appendUncertain, err)
	}
	// Confirm that the transaction failed before explicitly trying the next
	// event. Normal run teardown does not attempt an uncertain append again.
	events, err := st.Events(ctx, record.id)
	if err != nil || len(events) != 1 {
		t.Fatalf("failed transaction committed: %+v %v", events, err)
	}
	if record.nextEvidenceID() != "sqlite-sequence-000002" {
		t.Fatal("failed append consumed evidence ID")
	}
	succeeded, err := record.emit(ctx, contract.Event{Kind: contract.EventCommand, Command: &contract.Command{Shell: "printf test", CWD: "/workspace"}, Batch: 1, ToolCallID: "one"})
	if err != nil || succeeded.Sequence != 2 || record.sequence != 2 || record.appendUncertain {
		t.Fatalf("could not reuse next sequence after verified rollback: %+v %v", succeeded, err)
	}
	events, err = st.Events(ctx, record.id)
	if err != nil || len(events) != 2 || events[1].Sequence != 2 || events[1].Kind != contract.EventCommand {
		t.Fatalf("durable sequence has gaps: %+v %v", events, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = st.Append(cancelled, contract.Event{RunID: record.id, Sequence: 3, Kind: contract.EventCommand, At: succeeded.At})
	if !errors.Is(err, contract.ErrAppendNotStarted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("SQLite BeginTx cancellation lost known non-write classification: %v", err)
	}
}
