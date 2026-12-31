package model

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestUsageCost(t *testing.T) {
	decode := func(usage string) c.Decision {
		t.Helper()
		d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":` + usage + `}`))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := decode(`{"total_tokens":3,"cost":0}`); d.Cost != "0" || d.Tokens != 3 {
		t.Fatalf("free model: %+v", d)
	}
	if d := decode(`{"total_tokens":3,"cost":0.1}`); d.Cost != "0.1" {
		t.Fatalf("decimal: %+v", d)
	}
	if d := decode(`{"total_tokens":3,"cost":8.41005e-05}`); d.Cost != "0.0000841005" {
		t.Fatalf("scientific: %+v", d)
	}
	if d := decode(`{"total_tokens":3}`); d.Cost != "" || d.Tokens != 3 {
		t.Fatalf("missing cost: %+v", d)
	}
	if d := decode(`{"total_tokens":3,"cost":-1}`); d.Cost != "" {
		t.Fatalf("negative cost: %+v", d)
	}
}

func TestCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
		known bool
	}{
		{"0", 0, true}, {"42", 42, true}, {"null", 0, false}, {"-1", 0, false}, {`"bad"`, 0, false},
	} {
		d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"prompt_tokens_details":{"cached_tokens":` + tc.value + `}}}`))
		if err != nil || (d.CachedTokens != nil) != tc.known || (tc.known && *d.CachedTokens != tc.want) {
			t.Fatalf("cached_tokens=%s: %+v %v", tc.value, d, err)
		}
	}
}

func TestExactShell(t *testing.T) {
	const command = "cd /tmp && printf 'a\\nb' | sort"
	for _, key := range []string{"shell", "command"} {
		if got, ok := parseShell(json.RawMessage(content(map[string]string{key: command}))); !ok || got != command {
			t.Fatalf("%s: %q %v", key, got, ok)
		}
	}
	for _, s := range []string{`{"shell":""}`, `{"command":" \t\n"}`, `{"command":"a","shell":"b"}`, `{"command":"a","command":"b"}`, `{"command":"a","cwd":"."}`, `{"command":null}`, `{"command":"a"}{}`, `{"command":"\u0000"}`, `{"shell":"a","shell":"b"}`, `{"shell":"a","cwd":"."}`, `{"shell":null}`, `{"shell":"a"}{}`, `{"shell":"\u0000"}`} {
		if _, ok := parseShell(json.RawMessage(s)); ok {
			t.Error("accepted", s)
		}
		quoted, _ := json.Marshal(s)
		if _, ok := parseShell(quoted); ok {
			t.Error("accepted quoted", s)
		}
	}
	for _, s := range []string{``, `null`, `""`, `"pwd"`, `pwd`, `{}`} {
		if _, ok := parseShell(json.RawMessage(s)); ok {
			t.Error("accepted", s)
		}
	}
}

// Arguments arrive as the JSON string the API specifies, or as the object itself.
func TestArgumentEnvelope(t *testing.T) {
	for _, args := range []string{`"{\"shell\":\"pwd\"}"`, `{"shell":"pwd"}`, `{"command":"pwd"}`} {
		d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"a","function":{"name":"command","arguments":` + args + `}}]}}],"usage":{"total_tokens":1}}`))
		if err != nil || len(d.Calls) != 1 || d.Calls[0].Command.Shell != "pwd" {
			t.Fatalf("%s: %+v %v", args, d, err)
		}
	}
}

func TestFullCommandHistory(t *testing.T) {
	in := c.Input{Inventory: c.Inventory{Workspace: "/app"}}
	for batch := 1; batch <= 30; batch++ {
		id := strconv.Itoa(batch)
		in.History = append(in.History, c.Exchange{Batch: batch, ToolCallID: id, Command: c.Command{Shell: "echo " + id}, Result: c.Result{Stdout: "output " + id}})
	}
	in.History = append(in.History, c.Exchange{Batch: 30, ToolCallID: "extra", Command: c.Command{Shell: "pwd"}})
	in.JobUpdates = []c.JobUpdate{{AfterExchange: 1, Event: c.Event{Batch: 1, Message: "early update"}}}
	req, err := buildRequest("test", in)
	m := req.Messages
	if err != nil || len(m) != 64 || !strings.Contains(m[4].Content, "early update") {
		t.Fatalf("got %d messages, err=%v", len(m), err)
	}
	if !strings.Contains(m[1].Content, "/app") || strings.Contains(m[0].Content, "No repositories") || !strings.Contains(string(req.Tools[0].Function.Parameters), `"required":["shell"]`) || strings.Contains(string(req.Tools[0].Function.Parameters), `"command"`) {
		t.Fatal(m[:2], req.Tools)
	}
	var results int
	for _, msg := range m {
		for _, call := range msg.ToolCalls {
			if len(call.Function.Arguments) == 0 || call.Function.Arguments[0] != '"' {
				t.Fatalf("history arguments must be a JSON string: %s", call.Function.Arguments)
			}
		}
		if msg.Role != "tool" {
			continue
		}
		want := in.History[results]
		if msg.ToolCallID != want.ToolCallID || msg.Content != content(want.Result) {
			t.Fatalf("result %d: %+v", results, msg)
		}
		results++
	}
	if results != len(in.History) || len(m[len(m)-3].ToolCalls) != 2 {
		t.Fatal("missing result or split command batch")
	}
}
