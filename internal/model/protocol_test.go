package model

import (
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
	if got, ok := parseShell(content(map[string]string{"shell": command})); !ok || got != command {
		t.Fatal(got)
	}
	for _, s := range []string{`{"shell":"a","shell":"b"}`, `{"shell":"a","cwd":"."}`, `{"shell":null}`, `{"shell":"a"}{}`, `{"shell":"\u0000"}`} {
		if _, ok := parseShell(s); ok {
			t.Error("accepted", s)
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
	if !strings.Contains(m[1].Content, "/app") || strings.Contains(m[0].Content, "No repositories") {
		t.Fatal(m[:2])
	}
	var results int
	for _, msg := range m {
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
