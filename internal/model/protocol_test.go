package model

import (
	"errors"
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

func TestExactShell(t *testing.T) {
	const command = "cd /tmp && printf 'a\\nb' | sort"
	for _, key := range []string{"shell", "command"} {
		if got := parseShell(content(map[string]string{key: command})); got != command {
			t.Fatalf("%s: %q", key, got)
		}
	}
	for _, tc := range []struct{ raw, want string }{
		{`{"shell":"a","cwd":"."}`, "a"},
		{`{"command":"a","cwd":"."}`, "a"},
		{`{"shell":"a","command":"b"}`, "a"},
		{`{"command":null}`, `{"command":null}`},
		{`null`, `null`},
		{`{"cmd":"pwd"}`, `{"cmd":"pwd"}`},
		{`pwd`, "pwd"},
		{`"pwd"`, "pwd"},
		{``, ``},
		{`{"shell":"\u0000"}`, "\x00"},
	} {
		if got := parseShell(tc.raw); got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCommandArgumentsReachDecision(t *testing.T) {
	decode := func(arguments string) c.Decision {
		t.Helper()
		d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"a","function":{"name":"command","arguments":` + arguments + `}}]}}],"usage":{"total_tokens":1}}`))
		if err != nil || len(d.Calls) != 1 {
			t.Fatalf("%s: %+v %v", arguments, d, err)
		}
		return d
	}
	if d := decode(`"{\"command\":\"pwd\"}"`); d.Calls[0].Command.Shell != "pwd" {
		t.Fatalf("command key: %+v", d.Calls[0])
	}
	if d := decode(`{"shell":"pwd","cwd":"/tmp"}`); d.Calls[0].Command.Shell != "pwd" {
		t.Fatalf("object arguments: %+v", d.Calls[0])
	}
	if d := decode(`"{\"cmd\":\"pwd\"}"`); d.Calls[0].Command.Shell != `{"cmd":"pwd"}` {
		t.Fatalf("raw object text: %+v", d.Calls[0])
	}
	for _, empty := range []string{`""`, `null`, `{"shell":"  "}`} {
		if d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":"function","id":"a","function":{"name":"command","arguments":` + empty + `}}]}}],"usage":{"total_tokens":1}}`)); !errors.Is(err, c.ErrModelProtocol) || !strings.Contains(err.Error(), "empty_command") || len(d.Calls) != 0 {
			t.Fatalf("empty arguments %s ran: %+v %v", empty, d, err)
		}
	}
	d, err := decodeResponse([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}}],"usage":{"total_tokens":1}}`))
	if err != nil || len(d.Calls) != 1 || d.Calls[0].Command.Shell != "pwd" {
		t.Fatalf("non-command tool name: %+v %v", d, err)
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
