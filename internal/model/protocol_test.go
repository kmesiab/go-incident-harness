package model

import (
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

func TestHistoryWindow(t *testing.T) {
	in := c.Input{Inventory: c.Inventory{Workspace: "/app"}, History: []c.Exchange{
		{Batch: 1, ToolCallID: "expired"}, {Batch: 3, ToolCallID: "a"}, {Batch: 3, ToolCallID: "b"},
	}, JobUpdates: []c.JobUpdate{{AfterExchange: 3, Event: c.Event{Batch: 1, Message: "late result"}}}}
	req, err := buildRequest("test", in, 1)
	m := req.Messages
	if err != nil || len(m) != 7 || len(m[3].ToolCalls) != 2 || m[4].ToolCallID != "a" || m[5].ToolCallID != "b" || !strings.Contains(m[6].Content, "late result") {
		t.Fatalf("%+v %v", m, err)
	}
	if !strings.Contains(m[1].Content, "/app") || strings.Contains(m[0].Content, "No repositories") || strings.Contains(content(req), "expired") {
		t.Fatal(m)
	}
}
