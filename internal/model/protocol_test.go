package model

import (
	"strconv"
	"strings"
	"testing"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
)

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
