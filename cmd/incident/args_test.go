package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	for _, args := range [][]string{{}, {"nope"}, {"version", "extra"}, {"run", "--unknown"}, {"run"}, {"run", "--task", "x", "--event", "file"}, {"report"}, {"report", "--run-id", "../bad"}, {"replay", "--run-id", "good", "extra"}, {"validate", "--event", "bad"}, {"--version"}, {"version"}, {"help", "extra"}} {
		if _, err := parseArgs(args, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}, {"run", "--help"}} {
		var out, stderr bytes.Buffer
		a, err := parseArgs(args, &out, &stderr)
		if err != nil || !a.help || strings.Contains(out.String(), "version") {
			t.Fatalf("%v: %+v,%v", args, a, err)
		}
	}
	a, err := parseArgs([]string{"run", "--task", "investigate", "--config", "other.yml"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil || a.command != cmdRun || a.task != "investigate" || a.config != "other.yml" {
		t.Fatalf("%+v %v", a, err)
	}
}
