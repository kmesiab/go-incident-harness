package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/model"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

func TestRedactorKeepsPublicMetadataAndSecretsPrivate(t *testing.T) {
	r := newRedactor([]string{"host-model-key"}, map[string]string{
		"PGPORT":      "1", // short nonsecret metadata must not corrupt unrelated values
		"PGHOST":      "db.internal",
		"PGUSER":      "postgres",
		"AWS_REGION":  "us-east-1",
		"PGPASSWORD":  "fixture-private-password",
		"MONGODB_URI": "mongodb://fixture:private@db.internal/data",
		"GH_TOKEN":    "fixture-private-token",
		"UNKNOWN":     "unclassified-private-value",
	}, []string{"PGPORT", "PGHOST", "PGUSER", "AWS_REGION"})
	input := "1 transaction in us-east-1: postgres on db.internal:1; host-model-key fixture-private-password mongodb://fixture:private@db.internal/data fixture-private-token unclassified-private-value password=other-private-value"
	got := r.text(input)
	if !strings.Contains(got, "1 transaction in us-east-1: postgres on db.internal:1") {
		t.Fatal("nonsecret evidence metadata was corrupted")
	}
	for _, secret := range []string{"host-model-key", "fixture-private-password", "mongodb://fixture:private@db.internal/data", "fixture-private-token", "unclassified-private-value", "other-private-value"} {
		if strings.Contains(got, secret) {
			t.Fatal("redactor retained private value")
		}
	}
}

func TestRedactorPrivateValueOverridesPublicMetadata(t *testing.T) {
	r := newRedactor(nil, map[string]string{"PGHOST": "shared-value", "PGPASSWORD": "shared-value"}, []string{"PGHOST"})
	if strings.Contains(r.text("shared-value"), "shared-value") {
		t.Fatal("private value was disclosed via public metadata overlap")
	}
}

func TestRunRetainsNonsecretEvidence(t *testing.T) {
	const observation = "1 postgres transaction in us-east-1 at db.internal:1"
	const private = "fixture-private-db-password"
	const hostKey = "fixture-host-model-key"
	spec := baseSpec()
	spec.Worker.Env = map[string]string{"PGPORT": "1", "PGUSER": "postgres", "AWS_REGION": "us-east-1", "PGHOST": "db.internal", "PGPASSWORD": private}
	spec.Worker.PublicEnvKeys = []string{"PGPORT", "PGUSER", "AWS_REGION", "PGHOST"}
	spec.Secrets = []string{hostKey}
	spec.Task = observation + " " + private
	spec.Instructions = "Investigate " + observation
	spec.Worker.MaxOutputBytes = 512
	w := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
		if c.Shell != "printf "+observation {
			t.Fatal("command was not passed through unchanged")
		}
		return contract.Result{Stdout: observation + " " + private + " " + hostKey}, nil
	}}
	st := &fakeStore{}
	m := modelFn(func(_ context.Context, i contract.Input) (contract.Decision, error) {
		if !strings.Contains(i.Task, observation) || !strings.Contains(i.Instructions, observation) {
			t.Fatal("nonsecret task or instructions corrupted")
		}
		if strings.Contains(fmt.Sprintf("%+v", i), private) || strings.Contains(fmt.Sprintf("%+v", i), hostKey) {
			t.Fatal("secret supplied to model")
		}
		if len(i.History) == 0 {
			return contract.Decision{Calls: []contract.CommandCall{{Command: contract.Command{Shell: "printf " + observation}}}, Tokens: 1}, nil
		}
		if !strings.Contains(i.History[0].Result.Stdout, observation) {
			t.Fatal("nonsecret command output corrupted")
		}
		return contract.Decision{Report: observation + " " + private, Tokens: 1}, nil
	})
	got, err := Run(context.Background(), deps(w, st, m), spec)
	if err != nil || got.Status != contract.StatusComplete || !strings.Contains(got.Report, observation) {
		t.Fatal("expected completed investigation with metadata present")
	}
	assertNoPersistedSecrets(t, st, private, hostKey)
	if st.events[3].Result == nil || !strings.Contains(st.events[3].Result.Stdout, observation) ||
		!strings.Contains(st.final.Report, observation) {
		t.Fatal("nonsecret observation was lost in persisted evidence")
	}
}

func TestBasicAuthorizationRedaction(t *testing.T) {
	r := newRedactor(nil, nil, nil)
	// The fixture is a made-up Basic authorization token.
	got := r.text("curl trace: Authorization: Basic dGVzdDpwd2Q=\nAuthorization: bearer another-fixture\nHTTP/1.1 200 OK")
	if strings.Contains(got, "dGVzdDpwd2Q=") || strings.Contains(got, "another-fixture") ||
		!strings.Contains(got, "Authorization: Basic "+redacted) || !strings.Contains(got, "HTTP/1.1 200 OK") {
		t.Fatalf("authorization redaction failed: %q", got)
	}
}

func TestEscapedKnownCredentialsRedaction(t *testing.T) {
	r := newRedactor([]string{"pw\"danger", "pw\\danger"}, nil, nil)
	for _, tc := range []struct {
		input, want string
	}{
		{`{"message":"pw\"danger"}`, `{"message":"[REDACTED]"}`},
		{`{"message":"pw\\danger"}`, `{"message":"[REDACTED]"}`},
		{`{"message":"prefix \u0070w\u0022danger suffix","other":"ok"}`, `{"message":"prefix [REDACTED] suffix","other":"ok"}`},
		{`stderr: pw\"danger`, `stderr: [REDACTED]`},
		{`stderr: pw\\danger`, `stderr: [REDACTED]`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("redactor returned %q; expected %q", got, tc.want)
		}
	}
}

func TestEscapedCredentialsAndRejectedArgumentsStayOutOfRun(t *testing.T) {
	const fixture = "pw\"danger"
	const escaped = `pw\"danger`
	spec := baseSpec()
	spec.Worker.Env = map[string]string{"PGPASSWORD": fixture}
	spec.Worker.MaxOutputBytes = 4096
	spec.Task = `{"message":"` + escaped + `"}`
	st := &fakeStore{}
	w := &fakeWorker{execFn: func(_ context.Context, _ contract.Command) (contract.Result, error) {
		return contract.Result{Stdout: `{"message":"` + escaped + `"}`, Stderr: "Authorization: Basic dGVzdDpwd2Q="}, nil
	}}
	calls := 0
	m := modelFn(func(_ context.Context, i contract.Input) (contract.Decision, error) {
		calls++
		if strings.Contains(i.Task, escaped) || strings.Contains(i.Task, fixture) {
			t.Fatal("task leaked credential")
		}
		switch calls {
		case 1:
			return contract.Decision{Tokens: 1, Diagnostic: `{"shell":"test","password":"unconfigured-fixture","message":"` + escaped + `"}`}, contract.ErrModelProtocol
		case 2:
			return contract.Decision{Tokens: 1, Calls: []contract.CommandCall{{Command: contract.Command{Shell: "echo observation"}}}}, nil
		default:
			if len(i.History) != 1 || strings.Contains(i.History[0].Result.Stdout, escaped) || strings.Contains(i.History[0].Result.Stderr, "dGVzdDpwd2Q=") || !strings.Contains(i.History[0].Result.Stdout, redacted) {
				t.Fatal("history was not correctly redacted")
			}
			return contract.Decision{Tokens: 1, Report: "Investigation complete"}, nil
		}
	})
	got, err := Run(context.Background(), deps(w, st, m), spec)
	if err != nil || got.Status != contract.StatusComplete || calls != 3 || w.calls != 1 {
		t.Fatalf("unexpected investigation outcome: status %s, error %v", got.Status, err)
	}
	rejected := false
	for _, ev := range st.events {
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{fixture, escaped, "unconfigured-fixture", "dGVzdDpwd2Q=", "danger"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("credential persisted in event")
			}
		}
		if ev.Kind == contract.EventProtocolRejected {
			rejected = strings.Contains(ev.Message, redacted)
		}
	}
	if !rejected {
		t.Fatal("rejected argument diagnostic was not recorded in redacted form")
	}
}

func TestConfiguredURIPasswordFormsAreRedacted(t *testing.T) {
	r := newRedactor(nil, map[string]string{
		"MONGODB_URI":    "mongodb+srv://fixture:mongo%40fixture%3aextra@db.example/data",
		"DATABASE_URL":   "postgresql://reader:pg%20fixture%2Fextra@db.example:5432/data",
		"MULTI_HOST_URI": "mongodb://reader:multi%3Afixture@[::1]:27017,[::2]:27017/data",
	}, nil)
	for _, tc := range []string{"mongo@fixture:extra", "mongo%40fixture%3aextra", "pg fixture/extra", "pg%20fixture%2Fextra", "multi:fixture", "multi%3Afixture"} {
		got := r.text("credential observation: " + tc + "; rows=42")
		if got != "credential observation: "+redacted+"; rows=42" {
			t.Errorf("credential form was not redacted or metadata changed: %q", got)
		}
	}
}

func TestNestedJSONStringRedactsUnconfiguredCredentials(t *testing.T) {
	inner := `{"password":"unconfigured-inner-fixture","rows":42,"status":"ok"}`
	encoded, err := json.Marshal(map[string]string{"payload": inner})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := json.Marshal(map[string]string{"detail": string(encoded), "metadata": "keep exactly"})
	if err != nil {
		t.Fatal(err)
	}
	got := newRedactor(nil, nil, nil).text(string(outer))
	var decoded map[string]string
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded["metadata"] != "keep exactly" {
		t.Fatalf("outer structure changed: %q %v", got, err)
	}
	if err := json.Unmarshal([]byte(decoded["detail"]), &decoded); err != nil {
		t.Fatal(err)
	}
	want := `{"password":"[REDACTED]","rows":42,"status":"ok"}`
	if decoded["payload"] != want {
		t.Fatalf("nested credential retained or evidence changed: %q", decoded["payload"])
	}
	unchanged := `{"message":"a\\b","rows":42}`
	if got := newRedactor(nil, nil, nil).text(unchanged); got != unchanged {
		t.Fatalf("noncredential JSON spelling changed: %q", got)
	}
}

func TestURIPasswordAndNestedCredentialsStayOutOfHistoryAndStore(t *testing.T) {
	const decoded = "fixture@private:password"
	const encoded = "fixture%40private%3Apassword"
	const unknown = "newly-retrieved-fixture"
	const equivalent = "fixture%40private%3apassword"
	const redisSecret = "redis-password-fixture"
	nested, err := json.Marshal(map[string]string{"payload": `{"pass\u0077ord":"` + unknown + `","rows":42}`})
	if err != nil {
		t.Fatal(err)
	}
	spec := baseSpec()
	spec.Worker.Env = map[string]string{"MONGODB_URI": "mongodb://reader:" + encoded + "@db.example/data"}
	spec.Worker.MaxOutputBytes = 4096
	st := &fakeStore{}
	w := &fakeWorker{execFn: func(_ context.Context, c contract.Command) (contract.Result, error) {
		if c.Shell != "echo actual-observation" {
			t.Fatal("shell was altered")
		}
		return contract.Result{Stdout: string(nested), Stderr: "extracted " + decoded + " / " + encoded + " / " + equivalent + " redis://:" + redisSecret + "@cache.internal/0; status=200"}, nil
	}}
	calls := 0
	m := modelFn(func(_ context.Context, i contract.Input) (contract.Decision, error) {
		calls++
		switch calls {
		case 1:
			return contract.Decision{Tokens: 1, Diagnostic: string(nested)}, contract.ErrModelProtocol
		case 2:
			return contract.Decision{Tokens: 1, Calls: []contract.CommandCall{{Command: contract.Command{Shell: "echo actual-observation"}}}}, nil
		default:
			if len(i.History) != 1 {
				t.Fatal("missing history")
			}
			got := i.History[0].Result
			for _, secret := range []string{decoded, encoded, equivalent, unknown, redisSecret} {
				if strings.Contains(got.Stdout+got.Stderr, secret) {
					t.Fatal("credential disclosed to model")
				}
			}
			if !strings.Contains(got.Stdout, "42") || !strings.Contains(got.Stderr, "status=200") {
				t.Fatal("valid evidence removed")
			}
			return contract.Decision{Tokens: 1, Report: string(nested) + " " + decoded}, nil
		}
	})
	got, err := Run(context.Background(), deps(w, st, m), spec)
	if err != nil || got.Status != contract.StatusComplete || calls != 3 {
		t.Fatalf("unexpected run: %s %v", got.Status, err)
	}
	assertNoPersistedSecrets(t, st, decoded, encoded, equivalent, unknown, redisSecret)
	var rejected bool
	for _, ev := range st.events {
		if ev.Kind == contract.EventProtocolRejected {
			rejected = true
		}
	}
	if !rejected {
		t.Fatal("missing rejected diagnostic")
	}
}

func TestRepositoryDescriptionsRedacted(t *testing.T) {
	r := newRedactor([]string{"test-private-value"}, nil, nil)
	raw := contract.Inventory{RepositoryDescriptions: map[string]string{
		"app": "API source test-private-value",
	}}
	safe := r.inv(raw)
	if safe.RepositoryDescriptions["app"] != "API source [REDACTED]" ||
		raw.RepositoryDescriptions["app"] != "API source test-private-value" {
		t.Fatalf("description not redacted or input mutated: %+v", safe)
	}
}

func TestNestedJSONCredentialRedactionPreservesAllLevels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		secrets []string
		inner   string
		want    string
	}{
		{
			name:  "unknown credential pattern",
			inner: `{"password":"fresh-test-fixture"}`,
			want:  `{"password":"[REDACTED]"}`,
		},
		{
			name:    "configured escaped credentials",
			secrets: []string{`fixture"quote`, `fixture\backslash`},
			inner:   `{"text":"prefix fixture\"quote and fixture\\backslash suffix","rows":42}`,
			want:    `{"text":"prefix [REDACTED] and [REDACTED] suffix","rows":42}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer, err := json.Marshal(map[string]string{"message": tc.inner, "other": "keep this"})
			if err != nil {
				t.Fatal(err)
			}
			got := newRedactor(tc.secrets, nil, nil).text(string(outer))
			var decoded map[string]string
			if err := json.Unmarshal([]byte(got), &decoded); err != nil {
				t.Fatalf("outer JSON invalid: %v: %q", err, got)
			}
			if decoded["other"] != "keep this" || decoded["message"] != tc.want {
				t.Fatalf("outer or nested content changed incorrectly: %v", decoded)
			}
			if !json.Valid([]byte(decoded["message"])) {
				t.Fatalf("nested JSON invalid: %q", decoded["message"])
			}
		})
	}
}

func TestStructuredCredentialReviewCases(t *testing.T) {
	r := newRedactor(nil, map[string]string{"MONGODB_URI": "mongodb://reader:fixture%3aprivate@db.example/data"}, nil)
	for _, tc := range []struct{ input, want string }{
		{`{"pass\u0077ord":"fresh-fixture","rows":42}`, `{"pass\u0077ord":"[REDACTED]","rows":42}`},
		{`redis://:fixture-value@cache.internal:6379/0`, `redis://[REDACTED]@cache.internal:6379/0`},
		{`observed fixture%3Aprivate; rows=42`, `observed [REDACTED]; rows=42`},
		{`{"message":"password=\"fresh-fixture\"","rows":42}`, `{"message":"password=\"[REDACTED]\"","rows":42}`},
		{`{"message":"Authorization: Basic fresh-fixture\nHTTP 200","rows":42}`, `{"message":"Authorization: Basic [REDACTED]\nHTTP 200","rows":42}`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("input %q: got %q want %q", tc.input, got, tc.want)
		}
	}
}

func TestStructuredRedactionPreservesEmbeddedJSONAndDuplicateFields(t *testing.T) {
	r := newRedactor([]string{"123456"}, nil, nil)
	input := `INFO {"nested":[{"pass\u0077ord":{"value":"fixture"}},{"password":12345}],"repeat":1.00,"repeat":2e2,"message":123456,"keep":"unchanged\u0020text"} tail`
	want := `INFO {"nested":[{"pass\u0077ord":"[REDACTED]"},{"password":"[REDACTED]"}],"repeat":1.00,"repeat":2e2,"message":"[REDACTED]","keep":"unchanged\u0020text"} tail`
	got := r.text(input)
	if got != want || !json.Valid([]byte(strings.TrimSuffix(strings.TrimPrefix(got, "INFO "), " tail"))) {
		t.Fatalf("redaction changed unrelated JSON or corrupted output: %q", got)
	}
}

func TestKnownCredentialSpanningEmbeddedJSONBoundary(t *testing.T) {
	const secret = `prefix{"value":"fixture"}suffix`
	r := newRedactor([]string{secret}, nil, nil)
	for _, tc := range []struct{ input, want string }{
		{"observed " + secret + "; rows=42", "observed [REDACTED]; rows=42"},
		{`{"message":"prefix{\"value\":\"fixture\"}suffix","rows":42}`, `{"message":"[REDACTED]","rows":42}`},
		{`password='{"value":"fresh-fixture"}' rows=42`, `password="[REDACTED]" rows=42`},
		{`password={"value":"fresh-fixture"} rows=42`, `password=[REDACTED] rows=42`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("credential not safely masked or unrelated data changed: got %q want %q", got, tc.want)
		}
	}
}

func TestPercentEncodedPasswordPreservesUnrelatedEscapes(t *testing.T) {
	r := newRedactor(nil, map[string]string{"DATABASE_URL": "postgresql://reader:fixture%3aprivate@db.example/data"}, nil)
	for _, encoded := range []string{"fixture%3Aprivate", "%66ixture%3aprivate", "fixture%3A%70rivate"} {
		input := `{"message":"` + encoded + ` / unrelated%2Fpath","rows":42}`
		want := `{"message":"[REDACTED] / unrelated%2Fpath","rows":42}`
		if got := r.text(input); got != want {
			t.Errorf("credential not safely masked or unrelated encoding changed: %q", got)
		}
	}
}

func TestKnownCompositeCredentialsRedactedWithinJSON(t *testing.T) {
	r := newRedactor([]string{`{"x":1}`, `[1,2]`}, nil, nil)
	for _, tc := range []struct{ input, want string }{
		{`{"outer":{"x":1},"keep":42}`, `{"outer":"[REDACTED]","keep":42}`},
		{`[{"x":1},{"other":1},[1,2],3]`, `["[REDACTED]",{"other":1},"[REDACTED]",3]`},
		{`{"outer": {"x":1}, "object":{"x":10},"array":[0,[1,2]]}`, `{"outer": "[REDACTED]", "object":{"x":10},"array":[0,"[REDACTED]"]}`},
		{`INFO {"outer":{"x":1},"keep":42} end`, `INFO {"outer":"[REDACTED]","keep":42} end`},
		{`{"message":"{\"outer\":{\"x\":1},\"keep\":42}"}`, `{"message":"{\"outer\":\"[REDACTED]\",\"keep\":42}"}`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("composite credential not safely masked or evidence altered: got %q want %q", got, tc.want)
		}
	}
}

func TestKnownCompositeCredentialsStayOutOfHTTPAndSQLite(t *testing.T) {
	assertCredentialMaskedInHTTPAndSQLite(t, `{"x":1}`, `{"outer":{"x":1},"unchanged":42}`, `{"outer":"[REDACTED]","unchanged":42}`)
}

func TestMalformedJSONCredentialsStayOutOfHTTPAndSQLite(t *testing.T) {
	assertCredentialMaskedInHTTPAndSQLite(t, "test-secret", `[{"message":"test-\u0073ecret"},invalid]`, `[{"message":"[REDACTED]"},invalid]`)
}

func assertCredentialMaskedInHTTPAndSQLite(t *testing.T, secret, input, expected string) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if requests.Add(1) == 1 {
			if len(body.Messages) != 2 {
				t.Error("missing initial messages")
				return
			}
			var task struct {
				Task string `json:"task"`
			}
			if err := json.Unmarshal([]byte(body.Messages[1].Content), &task); err != nil || task.Task != expected {
				t.Errorf("incorrect model task: %+v (%v)", task, err)
			}
			fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"call1","type":"function","function":{"name":"command","arguments":"{\"shell\":\"true\"}"}}]}}],"usage":{"total_tokens":5}}`)
			return
		}
		if len(body.Messages) != 4 || body.Messages[3].Role != "tool" {
			t.Error("missing model tool output")
			return
		}
		var output contract.Result
		if err := json.Unmarshal([]byte(body.Messages[3].Content), &output); err != nil || output.Stdout != expected {
			t.Errorf("incorrect model output: %+v (%v)", output, err)
		}
		// The final report itself is also untrusted content.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": input}}},
			"usage":   map[string]int{"total_tokens": 5},
		})
	}))
	defer server.Close()
	m, err := model.New(model.Config{Endpoint: server.URL + "/v1", Model: "fixture-model", APIKey: "fixture-key", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.New(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	spec := baseSpec()
	spec.Task = input
	spec.Worker.Env = map[string]string{"AUTH": secret}
	w := &fakeWorker{execFn: func(context.Context, contract.Command) (contract.Result, error) {
		return contract.Result{Stdout: input}, nil
	}}
	result, err := Run(context.Background(), Dependencies{
		Model:       m,
		Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) { return w, nil }),
		Store:       db,
	}, spec)
	if err != nil || !result.Finalized || result.Status != contract.StatusComplete || result.Report != expected || requests.Load() != 2 || w.calls != 1 {
		t.Fatalf("run=%+v requests=%d commands=%d error=%v", result, requests.Load(), w.calls, err)
	}
	events, err := db.Events(context.Background(), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var started, commandResult, report bool
	for _, event := range events {
		switch event.Kind {
		case contract.EventStarted:
			started = event.Task == expected
		case contract.EventResult:
			commandResult = event.Result != nil && event.Result.Stdout == expected
		case contract.EventReport:
			report = event.Message == expected
		}
	}
	persisted, err := db.Get(context.Background(), result.RunID)
	if err != nil || persisted.Report != expected || !started || !commandResult || !report {
		t.Fatalf("persisted run or events missing redacted content: %+v (%v)", persisted, err)
	}
}

func TestMalformedJSONMasksKnownEscapedCredentials(t *testing.T) {
	r := newRedactor([]string{"test-secret"}, nil, nil)
	for _, tc := range []struct{ input, want string }{
		{`[{"message":"test-\u0073ecret"}`, `[{"message":"[REDACTED]"}`},
		{`[{"message":"test-\u0073ecret"},invalid]`, `[{"message":"[REDACTED]"},invalid]`},
		{`INFO {"message":"prefix test-\u0073ecret suffix","rows":42,invalid`, `INFO {"message":"prefix [REDACTED] suffix","rows":42,invalid`},
		{`INFO {"message":"keep\u0020exactly","rows":42,invalid`, `INFO {"message":"keep\u0020exactly","rows":42,invalid`},
		{`INFO {"message":"prefix test-\u0073ecret suffix`, `INFO {"message":"prefix [REDACTED] suffix`},
		{`INFO {"message":"test-\u0073ecret\q",invalid`, `INFO {"message":"[REDACTED]",invalid`},
	} {
		if got := r.text(tc.input); got != tc.want {
			t.Errorf("malformed JSON redaction got %q want %q", got, tc.want)
		}
	}
}
