package model

import "testing"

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
