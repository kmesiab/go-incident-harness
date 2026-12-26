package engine

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

func TestEncodedHostOnlySecretCannotEnterWorkerConfig(t *testing.T) {
	spec := baseSpec()
	spec.Secrets = []string{"fixture/key"}
	spec.Worker.Env["MONGODB_URI"] = "mongodb://u:fixture%2Fkey@db/app"
	w := &fakeWorker{}
	s := &fakeStore{}
	d := deps(w, s, func(context.Context, contract.Input) (contract.Decision, error) {
		t.Fatal("invalid worker config reached model")
		return contract.Decision{}, nil
	})
	provisioned := false
	d.Environment = envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) {
		provisioned = true
		return w, nil
	})
	_, err := Run(context.Background(), d, spec)
	if err == nil || err.Error() != "worker configuration contains a host-only secret" ||
		provisioned || len(s.events) != 0 || s.finalCalls != 0 {
		t.Fatalf("host-only worker config leak: %v", err)
	}
}

func TestShellQuotedKnownCredentialsAreRedacted(t *testing.T) {
	r := newRedactor(nil, map[string]string{"PGPASSWORD": "fixture'private"}, nil)
	for _, tc := range []struct{ input, want string }{
		{`PGPASSWORD='fixture'\''private' rows=42`, "PGPASSWORD=[REDACTED] rows=42"},
		{`observed 'fixture'\''private' rows=42`, "observed [REDACTED] rows=42"},
		{`{"message":"PGPASSWORD='fixture'\\''private' rows=42","count":42}`, `{"message":"PGPASSWORD=[REDACTED] rows=42","count":42}`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("credential fragment retained or evidence altered: got %q want %q", got, tc.want)
		}
	}
}

func TestShellQuotedKnownCredentialsStayOutOfHistoryAndSQLite(t *testing.T) {
	const input = `PGPASSWORD='fixture'\''private' rows=42`
	const expected = "PGPASSWORD=[REDACTED] rows=42"
	spec := baseSpec()
	spec.Worker.Env = map[string]string{"PGPASSWORD": "fixture'private"}
	spec.Worker.MaxOutputBytes = 4096
	db, err := store.New(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{Stdout: input}, nil
	}}
	m := modelFn(func(_ context.Context, in contract.Input) (contract.Decision, error) {
		if len(in.History) == 0 {
			return contract.Decision{Tokens: 1, Calls: []contract.CommandCall{{Command: contract.Command{Shell: "true"}}}}, nil
		}
		if len(in.History) != 1 || in.History[0].Result.Stdout != expected {
			t.Fatalf("model history contained credential or lost evidence: %+v", in.History)
		}
		return contract.Decision{Tokens: 1, Report: input}, nil
	})
	result, err := Run(context.Background(), Dependencies{
		Model:       m,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Store:       db,
	}, spec)
	if err != nil || !result.Finalized || result.Status != contract.StatusComplete || result.Report != expected || w.calls != 1 {
		t.Fatalf("unexpected run: %+v, error=%v", result, err)
	}
	events, err := db.Events(context.Background(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var captured bool
	for _, event := range events {
		if event.Kind == contract.EventResult {
			captured = event.Result != nil && event.Result.Stdout == expected
		}
	}
	persisted, err := db.Get(context.Background(), result.RunID)
	if err != nil || !captured || persisted.Report != expected {
		t.Fatalf("redacted evidence or report missing: %+v, error=%v", persisted, err)
	}
}
