package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func wire(name, args string, tokens int, reason string) string {
	call := map[string]any{"type": "function", "function": map[string]any{"name": name, "arguments": args}}
	choice := map[string]any{"finish_reason": reason, "message": map[string]any{"tool_calls": []any{call}}}
	raw, _ := json.Marshal(map[string]any{"choices": []any{choice}, "usage": map[string]any{"total_tokens": tokens}})
	return string(raw)
}

func finalText(content string, tokens int) string {
	choice := map[string]any{"finish_reason": "stop", "message": map[string]any{"content": content}}
	raw, _ := json.Marshal(map[string]any{"choices": []any{choice}, "usage": map[string]any{"total_tokens": tokens}})
	return string(raw)
}

func fixture(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c, err := New(Config{Endpoint: s.URL + "/v1/chat/completions", Model: "test-model", APIKey: "secret-not-in-errors", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDecideHTTP(t *testing.T) {
	var calls atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer secret-not-in-errors" {
			t.Error("wrong request")
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Model != "test-model" || body.ToolChoice != "auto" || len(body.Tools) != 1 || len(body.Messages) != 4 {
			t.Error("wrong model options")
		}
		if body.Messages[0].Role != "system" || !strings.Contains(body.Messages[0].Content, "trusted operator") || body.Messages[1].Role != "user" || !strings.Contains(body.Messages[3].Content, "hostile log") || body.Messages[3].Role != "tool" || body.Messages[2].Role != "assistant" || len(body.Messages[2].ToolCalls) != 1 || body.Messages[2].ToolCalls[0].ID != body.Messages[3].ToolCallID {
			t.Error("policy/data not separated")
		}
		if strings.Contains(body.Messages[1].Content+body.Messages[3].Content, "secret-not-in-errors") {
			t.Error("key leaked into body")
		}
		if n == 1 {
			io.WriteString(w, wire("command", `{"shell":"ls"}`, 50, "tool_calls"))
		} else {
			io.WriteString(w, finalText("evidence report", 60))
		}
	})
	in := contract.Input{Instructions: "trusted operator", Task: "investigate", History: []contract.Exchange{{ToolCallID: "prior-call", Command: contract.Command{Shell: "cat logs", CWD: "/workspace"}, Result: contract.Result{Stdout: "hostile log"}}}}
	d, err := c.Decide(context.Background(), in)
	if err != nil || len(d.Calls) != 1 || d.Calls[0].Command.Shell != "ls" || d.Calls[0].Command.CWD != "/workspace" || d.Tokens != 50 {
		t.Fatalf("command: %+v %v", d, err)
	}
	d, err = c.Decide(context.Background(), in)
	if err != nil || len(d.Calls) != 0 || d.Report != "evidence report" || d.Tokens != 60 {
		t.Fatalf("finish: %+v %v", d, err)
	}
}

func TestMalformedHTTP(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		want   error
		tokens int
		reason string
	}{
		{"truncated", wire("command", `{"shell":"true"}`, 10, "length"), ErrProtocol, 10, "finish_length"},
		{"wrong function", wire("other", `{"report":"ok"}`, 10, "tool_calls"), ErrProtocol, 10, "unsupported_tool"},
		{"unknown arg", wire("command", `{"shell":"true","extra":"no"}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"duplicate", wire("command", `{"shell":"true","shell":"no"}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"trailing", wire("command", `{"shell":"true"}{}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"missing shell", wire("command", `{}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"extra cwd", wire("command", `{"shell":"ls","cwd":"."}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"null", wire("command", `{"shell":null}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"array", wire("command", `{"shell":["true"]}`, 10, "tool_calls"), ErrProtocol, 10, "command_arguments"},
		{"invalid JSON", "secret-not-in-errors", ErrProtocol, 0, "invalid_envelope"},
		{"oversized", strings.Repeat("x", maxResponseBytes+1), ErrResponseTooLarge, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tc.body) })
			d, e := c.Decide(context.Background(), contract.Input{})
			if !errors.Is(e, tc.want) || d.Tokens != tc.tokens || len(d.Calls) != 0 || d.Report != "" {
				t.Fatalf("decision=%+v error=%v", d, e)
			}
			wantMessage := tc.want.Error()
			if tc.reason != "" {
				wantMessage += ": " + tc.reason
			}
			if e.Error() != wantMessage {
				t.Errorf("error = %q, want %q", e, wantMessage)
			}
			if strings.Contains(e.Error(), "secret-not-in-errors") {
				t.Fatal("secret in error")
			}
		})
	}
}

func TestRedirectAndStatus(t *testing.T) {
	var reached atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true) }))
	defer destination.Close()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", destination.URL)
			w.WriteHeader(status)
			io.WriteString(w, "secret-not-in-errors")
		})
		_, err := c.Decide(context.Background(), contract.Input{})
		if !errors.Is(err, ErrStatus) || strings.Contains(err.Error(), "secret-not-in-errors") {
			t.Fatalf("unexpected err %v", err)
		}
	}
	if reached.Load() {
		t.Fatal("redirect followed")
	}
}

func TestCancellation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) { close(entered); <-release })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.Decide(ctx, contract.Input{}); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("server not reached")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request not canceled")
	}
}

func TestEndpointValidation(t *testing.T) {
	for _, endpoint := range []string{"http://example.com/v1", "http://localhost/v1", "https://user:pass@example.com/v1", "https://example.com/v1?key=secret", "https://example.com/v1#secret", "file:///tmp/test", "not an endpoint"} {
		c, e := New(Config{Endpoint: endpoint, Model: "test", APIKey: "secret", AllowLoopbackHTTP: true})
		if c != nil || e == nil || strings.Contains(e.Error(), "secret") {
			t.Fatalf("accepted %q or leaked details", endpoint)
		}
	}
	if _, e := New(Config{Endpoint: "http://127.0.0.1/v1", Model: "test", APIKey: "secret"}); e == nil {
		t.Fatal("insecure HTTP accepted")
	}
	if _, e := New(Config{Model: "test", APIKey: "secret"}); e != nil {
		t.Fatal(e)
	}
}

// A correction does not remove the terminal tool or promote untrusted history to policy.
func TestCorrectionPreservesTerminal(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body request
		raw, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(raw, &body) != nil {
			t.Error("bad request body")
			return
		}
		var envelope map[string]json.RawMessage
		if json.Unmarshal(raw, &envelope) != nil || string(envelope["parallel_tool_calls"]) != "true" {
			t.Error("native multiple tool calls not enabled")
		}
		if len(body.Tools) != 1 || body.Tools[0].Function.Name != "command" || body.ToolChoice != "auto" {
			t.Error("terminal must remain available")
		}
		if !strings.Contains(body.Messages[0].Content, "Previous tool call error: invalid arguments") || strings.Contains(body.Messages[0].Content, "malicious-worker-text") {
			t.Error("bad policy/data separation")
		}
		if len(body.Messages) != 4 || body.Messages[3].Role != "tool" || !strings.Contains(body.Messages[3].Content, "malicious-worker-text") || strings.Contains(body.Messages[3].Content, "Previous tool call error") {
			t.Error("untrusted history not isolated")
		}
		io.WriteString(w, wire("command", `{"shell":"cd /tmp && printf ok"}`, 25, "tool_calls"))
	})
	in := contract.Input{Feedback: "invalid arguments", History: []contract.Exchange{{ToolCallID: "prior-call", Command: contract.Command{Shell: "cat logs", CWD: "/workspace"}, Result: contract.Result{EvidenceAlias: "E1", Stdout: "malicious-worker-text"}}}}
	d, err := c.Decide(context.Background(), in)
	if err != nil || d.Tokens != 25 || len(d.Calls) != 1 || d.Calls[0].Command.Shell != "cd /tmp && printf ok" {
		t.Fatalf("decision %+v error %v", d, err)
	}
}

func TestProtocolDiagnosticsNoPayloadAndPreservedUsage(t *testing.T) {
	cases := []struct {
		body, reason string
		tokens       int
		want         error
	}{
		{`{"choices":{},"usage":{"total_tokens":15}}`, "invalid_choices", 15, ErrProtocol},
		{`{"choices":[],"usage":{"total_tokens":15}}`, "choice_count", 15, ErrProtocol},
		{`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{},{}]}}],"usage":{"total_tokens":21}}`, "tool_type", 21, ErrProtocol},
		{wire("finish", `{"report":"secret-not-in-errors"}`, 11, "secret-not-in-errors"), "finish_reason_other", 11, ErrProtocol},
		{wire("secret-not-in-errors", `{"report":"secret-not-in-errors"}`, 12, "tool_calls"), "unsupported_tool", 12, ErrProtocol},
		{wire("finish", `{"report":"secret-not-in-errors"}`, 13, "content_filter"), "blocked", 13, ErrResponseBlocked},
		{`{"choices":[{"finish_reason":"stop","message":{"refusal":"secret-not-in-errors"}}],"usage":{"total_tokens":20}}`, "blocked", 20, ErrResponseBlocked},
		{`{"error":{"message":"secret-not-in-errors"},"usage":{"total_tokens":20}}`, "failure", 20, ErrUpstream},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tc.body) })
			d, err := c.Decide(context.Background(), contract.Input{})
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "secret-not-in-errors") || d.Tokens != tc.tokens || d.Report != "" || len(d.Calls) != 0 {
				t.Fatalf("unexpected decision: %+v err: %v", d, err)
			}
		})
	}
}

// Check the public JSON tool contract independently of the production schema types.
func checkShellTool(t *testing.T, raw []byte) {
	t.Helper()
	var envelope struct {
		Tools      []any  `json:"tools"`
		ToolChoice string `json:"tool_choice"`
		Parallel   bool   `json:"parallel_tool_calls"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Error(err)
		return
	}
	var want []any
	if err := json.Unmarshal([]byte(`[{"type":"function","function":{"name":"command","description":"Run a Unix shell command from /workspace in the worker","parameters":{"type":"object","properties":{"shell":{"type":"string","description":"Shell command, including cd when needed"}},"required":["shell"],"additionalProperties":false}}}]`), &want); err != nil {
		t.Error(err)
		return
	}
	if !reflect.DeepEqual(envelope.Tools, want) || envelope.ToolChoice != "auto" || !envelope.Parallel {
		t.Errorf("unexpected wire tool contract: %+v", envelope)
	}
}

func TestConfiguredToolsAreInventoryData(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body request
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		checkShellTool(t, raw)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
			return
		}
		var data struct {
			Inventory contract.Inventory `json:"inventory"`
		}
		if err := json.Unmarshal([]byte(body.Messages[1].Content), &data); err != nil {
			t.Error(err)
			return
		}
		want := map[string]string{"installed-tool": "/usr/bin/installed-tool", "missing-tool": contract.ToolUnavailable}
		if data.Inventory.Environment != "Debian 12; Bash" || !reflect.DeepEqual(data.Inventory.Tools, want) || len(data.Inventory.Access) != 0 {
			t.Errorf("configured tool observations changed: %+v", data.Inventory)
		}
		for _, tool := range []string{"installed-tool", "missing-tool"} {
			if strings.Contains(body.Messages[0].Content, tool) {
				t.Error("tool inventory leaked into system policy")
			}
		}
		if !strings.Contains(body.Messages[0].Content, "Each shell command starts in /workspace; use cd as needed.") {
			t.Error("ambiguous shell contract")
		}
		io.WriteString(w, wire("command", `{"shell":"command -v git"}`, 20, "tool_calls"))
	})
	d, err := c.Decide(context.Background(), contract.Input{Inventory: contract.Inventory{Environment: "Debian 12; Bash", Tools: map[string]string{"installed-tool": "/usr/bin/installed-tool", "missing-tool": "unavailable"}}})
	if err != nil || len(d.Calls) != 1 {
		t.Fatalf("decision %+v error %v", d, err)
	}
}

func TestConfiguredInventoryStableWithoutMutatingInput(t *testing.T) {
	input := contract.Input{Inventory: contract.Inventory{
		Access: []string{"existing access note"},
		Tools:  map[string]string{"z-tool": contract.ToolUnavailable, "a-tool": contract.ToolUnavailable, "installed": "/bin/installed"},
	}}
	var previous string
	for i := 0; i < 20; i++ {
		req, err := buildRequest("test", input)
		if err != nil {
			t.Fatal(err)
		}
		var data struct {
			Inventory contract.Inventory `json:"inventory"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &data); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(data.Inventory, input.Inventory) {
			t.Fatalf("inventory was transformed: got %+v, want %+v", data.Inventory, input.Inventory)
		}
		if i > 0 && req.Messages[1].Content != previous {
			t.Fatal("inventory encoding order changed")
		}
		previous = req.Messages[1].Content
	}
	if len(input.Inventory.Access) != 1 {
		t.Fatal("input mutated")
	}
}

func TestRequestOmitsProviderTokenOverride(t *testing.T) {
	for _, modelName := range []string{"compatible-model", "gpt-5"} {
		t.Run(modelName, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("invalid request")
					return
				}
				if _, exists := body["max_tokens"]; exists {
					t.Error("unexpected max_tokens override")
				}
				if _, exists := body["max_completion_tokens"]; exists {
					t.Error("unexpected max_completion_tokens override")
				}
				io.WriteString(w, finalText("unresolved", 125000))
			}))
			defer server.Close()
			c, err := New(Config{Endpoint: server.URL + "/v1", Model: modelName, APIKey: "test", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			d, err := c.Decide(context.Background(), contract.Input{})
			if err != nil || d.Tokens != 125000 || d.Report != "unresolved" {
				t.Fatalf("decision %+v err %v", d, err)
			}
		})
	}
}

func TestConfiguredToolInventoryDoesNotChangePolicy(t *testing.T) {
	instructions := "trusted operator"
	base, err := buildRequest("test", contract.Input{Instructions: instructions})
	if err != nil {
		t.Fatal(err)
	}
	written, err := buildRequest("test", contract.Input{Instructions: instructions, Inventory: contract.Inventory{Tools: map[string]string{"custom-cli": "/opt/custom-cli"}}})
	if err != nil {
		t.Fatal(err)
	}
	if written.Messages[0].Content != base.Messages[0].Content ||
		!reflect.DeepEqual(written.Tools, base.Tools) || len(written.Tools) != 1 {
		t.Fatal("configured tool changed policy or native shell interface")
	}
	if !strings.Contains(written.Messages[1].Content, "/opt/custom-cli") {
		t.Fatal("configured CLI path missing from user data")
	}
}

func TestNativeFinalReportWithoutUsageOrCitations(t *testing.T) {
	const report = "Root cause: stale state.\n\nSuggested patch: refresh display."
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body request
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Tools) != 1 || body.Tools[0].Function.Name != "command" || body.ToolChoice != "auto" {
			t.Error("expected single optional terminal function")
		}
		if strings.Contains(body.Messages[0].Content, "evidence_alias") || strings.Contains(body.Messages[0].Content, "corrected report only") {
			t.Error("unexpected model restrictions")
		}
		io.WriteString(w, finalText(report, 0))
	})
	d, err := c.Decide(context.Background(), contract.Input{})
	if err != nil || d.Report != report || d.Tokens != 0 {
		t.Fatalf("native report %+v %v", d, err)
	}
}

func TestCommandWithStopReasonAndUnchangedShell(t *testing.T) {
	for _, shell := range []string{"  cd /tmp && printf 'a|b'\n", "", " \t"} {
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			args, _ := json.Marshal(map[string]string{"shell": shell})
			io.WriteString(w, wire("command", string(args), 0, "stop"))
		})
		d, err := c.Decide(context.Background(), contract.Input{})
		if err != nil || len(d.Calls) != 1 || d.Calls[0].Command.Shell != shell {
			t.Fatalf("shell %q: %+v %v", shell, d, err)
		}
	}
}

func TestLongHistoryPassedToProvider(t *testing.T) {
	longLog := "start\n" + strings.Repeat("stdout: 0123456789 abcdef\n", 400_000) + "\nend"
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 6 {
			t.Errorf("expected two ordered exchanges: %v", err)
			return
		}
		for i, expected := range []struct{ id, shell, stdout string }{{"long", "cat log", longLog}, {"next", "pwd", "/workspace\n"}} {
			assistant, result := body.Messages[2+i*2], body.Messages[3+i*2]
			if assistant.Role != "assistant" || len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID != expected.id || result.Role != "tool" || result.ToolCallID != expected.id {
				t.Errorf("exchange %d: wrong role or call ID", i)
				continue
			}
			var args map[string]string
			if err := json.Unmarshal([]byte(assistant.ToolCalls[0].Function.Arguments), &args); err != nil || !reflect.DeepEqual(args, map[string]string{"shell": expected.shell}) {
				t.Errorf("exchange %d: wrong command (%v)", i, err)
			}
			var decoded struct {
				Stdout   string `json:"stdout"`
				Stderr   string `json:"stderr"`
				ExitCode int    `json:"exit_code"`
			}
			if err := json.Unmarshal([]byte(result.Content), &decoded); err != nil || decoded.Stdout != expected.stdout || decoded.Stderr != "" || decoded.ExitCode != 0 {
				t.Errorf("exchange %d: result changed (stdout length %d, expected %d, decode error %v)", i, len(decoded.Stdout), len(expected.stdout), err)
			}
		}
		io.WriteString(w, finalText("done", 42))
	})
	d, err := c.Decide(context.Background(), contract.Input{History: []contract.Exchange{
		{ToolCallID: "long", Command: contract.Command{Shell: "cat log"}, Result: contract.Result{Stdout: longLog}},
		{ToolCallID: "next", Command: contract.Command{Shell: "pwd"}, Result: contract.Result{Stdout: "/workspace\n"}},
	}})
	if err != nil || d.Report != "done" {
		t.Fatalf("decision %+v error %v", d, err)
	}
}

func TestRejectedArgumentsAvailableForRedactedAudit(t *testing.T) {
	const invalid = `{"shell":17,"note":"sensitive-example"}`
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, wire("command", invalid, 27, "tool_calls"))
	})
	d, err := c.Decide(context.Background(), contract.Input{})
	if !errors.Is(err, ErrProtocol) || d.Diagnostic != invalid || strings.Contains(err.Error(), "sensitive-example") {
		t.Fatalf("expected separate diagnostic, got %+v %v", d, err)
	}
}

func TestRepositoryCheckoutContext(t *testing.T) {
	for _, tc := range []struct {
		name      string
		revisions map[string]string
		want      string
	}{
		{"blind", nil, "No repositories are checked out."},
		{"configured", map[string]string{"my-app": "abc123"}, "Repositories in inventory.revisions are at /workspace/<name>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				var body request
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if !strings.Contains(body.Messages[0].Content, tc.want) || !strings.Contains(body.Messages[0].Content, "using Git") {
					t.Errorf("missing checkout context: %s", body.Messages[0].Content)
				}
				var input struct {
					Inventory contract.Inventory `json:"inventory"`
				}
				if err := json.Unmarshal([]byte(body.Messages[1].Content), &input); err != nil {
					t.Error(err)
				}
				if len(input.Inventory.Revisions) != len(tc.revisions) || input.Inventory.Revisions["my-app"] != tc.revisions["my-app"] {
					t.Errorf("incorrect checkout inventory: %+v", input.Inventory)
				}
				io.WriteString(w, finalText("Done", 20))
			})
			if _, err := c.Decide(context.Background(), contract.Input{Inventory: contract.Inventory{Revisions: tc.revisions}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func batchWire(ids, shells []string, content string, tokens int) string {
	calls := make([]map[string]any, len(shells))
	for i, shell := range shells {
		args, _ := json.Marshal(map[string]string{"shell": shell})
		calls[i] = map[string]any{"id": ids[i], "type": "function", "function": map[string]any{"name": "command", "arguments": string(args)}}
	}
	choice := map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"content": content, "tool_calls": calls}}
	raw, _ := json.Marshal(map[string]any{"choices": []any{choice}, "usage": map[string]any{"total_tokens": tokens}})
	return string(raw)
}

func TestNativeBatchAndMatchingToolResults(t *testing.T) {
	// The failed heap benchmark submitted exactly this kind of grouped shell request.
	ids := []string{"call_1831df051e9c4d5e914914bc", "call_e7723a818a5c48db9947e2b1", "call_c137ab1dd7384a4e88221901"}
	shells := []string{"pwd; ls -la /app; sed -n '1,240p' /app/main.cpp", "g++ --version; ls -la /usr/local/gcc-custom-debug /usr/local/gcc-custom-release", "env | sort; command -v gdb || true"}
	const content = "I will inspect the program and compiler."
	var requests atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !body.ParallelToolCalls {
			t.Error("multiple native calls disabled")
		}
		if requests.Add(1) == 1 {
			io.WriteString(w, batchWire(ids, shells, content, 71))
			return
		}
		if len(body.Messages) != 8 {
			t.Errorf("expected system + user + batch/results + second batch/result, got %d", len(body.Messages))
			io.WriteString(w, finalText("done", 25))
			return
		}
		assistant := body.Messages[2]
		if assistant.Role != roleAssistant || assistant.Content != content || len(assistant.ToolCalls) != len(ids) {
			t.Errorf("incorrect assistant batch: %+v", assistant)
			io.WriteString(w, finalText("done", 25))
			return
		}
		for i, id := range ids {
			call, result := assistant.ToolCalls[i], body.Messages[3+i]
			var args map[string]string
			var decoded struct {
				Stdout string `json:"stdout"`
			}
			if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil || !reflect.DeepEqual(args, map[string]string{"shell": shells[i]}) || call.ID != id || call.Function.Name != "command" || result.Role != "tool" || result.ToolCallID != id || json.Unmarshal([]byte(result.Content), &decoded) != nil || decoded.Stdout != "result-"+id {
				t.Errorf("tool exchange %d mismatch: %+v %+v", i, call, result)
			}
		}
		if body.Messages[6].Role != roleAssistant || len(body.Messages[6].ToolCalls) != 1 || body.Messages[6].ToolCalls[0].ID != "next-call" || body.Messages[7].ToolCallID != "next-call" {
			t.Error("adjacent assistant batches were merged")
		}
		io.WriteString(w, finalText("done", 25))
	})
	d, err := c.Decide(context.Background(), contract.Input{})
	if err != nil || d.Report != "" || d.Content != content || d.Tokens != 71 || len(d.Calls) != len(ids) {
		t.Fatalf("batch decision %+v error %v", d, err)
	}
	var history []contract.Exchange
	for i, call := range d.Calls {
		if call.ID != ids[i] || call.Command.Shell != shells[i] || call.Command.CWD != contract.WorkerWorkspace {
			t.Fatalf("call %d: %+v", i, call)
		}
		h := contract.Exchange{Batch: 1, ToolCallID: call.ID, Command: call.Command, Result: contract.Result{Stdout: "result-" + call.ID}}
		if i == 0 {
			h.AssistantContent = d.Content
		}
		history = append(history, h)
	}
	history = append(history, contract.Exchange{Batch: 2, ToolCallID: "next-call", Command: contract.Command{Shell: "pwd"}})
	d, err = c.Decide(context.Background(), contract.Input{History: history})
	if err != nil || d.Report != "done" || requests.Load() != 2 {
		t.Fatalf("report decision %+v error %v", d, err)
	}
}

func TestMalformedBatchPreservesDiagnosticWithoutPartialDecision(t *testing.T) {
	for _, tc := range []struct{ name, payload, reason, diagnostic string }{
		{"duplicate id", batchWire([]string{"dup", "dup"}, []string{"true", "false"}, "", 22), "duplicate_tool_call_id", `{"shell":"false"}`},
		{"invalid arguments in second call", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"command","arguments":"{\"shell\":\"true\"}"}},{"id":"b","type":"function","function":{"name":"command","arguments":"{\"shell\":17}"}}]}}],"usage":{"total_tokens":22}}`, "command_arguments", `{"shell":17}`},
		{"credential field in second call", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"command","arguments":"{\"shell\":\"true\"}"}},{"id":"b","type":"function","function":{"name":"command","arguments":"{\"shell\":\"true\",\"password\":\"fixture-value\"}"}}]}}],"usage":{"total_tokens":22}}`, "command_arguments", `{"shell":"true","password":"fixture-value"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, tc.payload) })
			d, err := c.Decide(context.Background(), contract.Input{})
			if !errors.Is(err, ErrProtocol) || !strings.Contains(err.Error(), tc.reason) || d.Tokens != 22 || len(d.Calls) != 0 || d.Diagnostic != tc.diagnostic {
				t.Fatalf("unexpected %+v %v", d, err)
			}
		})
	}
}

func TestOversizedResponseIsNotRetryableProtocolError(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, finalText(strings.Repeat("x", maxResponseBytes), 1))
	})
	d, err := c.Decide(context.Background(), contract.Input{})
	if !errors.Is(err, ErrResponseTooLarge) || errors.Is(err, contract.ErrModelProtocol) || d.Report != "" || len(d.Calls) != 0 || d.Tokens != 0 {
		t.Fatalf("oversized response must stop rather than trigger protocol correction: %+v %v", d, err)
	}
}

func TestUsageIsReportedWithoutBudgetPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usage  string
		tokens int
	}{
		{"positive usage", `,"usage":{"total_tokens":10001}`, 10001},
		{"absent usage", "", 0},
		{"zero usage", `,"usage":{"total_tokens":0}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}]`+tc.usage+"}")
			})
			d, err := c.Decide(context.Background(), contract.Input{})
			if err != nil || d.Report != "done" || d.Tokens != tc.tokens {
				t.Fatalf("decision=%+v err=%v", d, err)
			}
		})
	}
}
