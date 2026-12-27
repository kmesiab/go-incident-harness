package worker

import (
	"os/exec"
	"testing"
)

func TestOversizeCaptureDrainsBothStreams(t *testing.T) {
	dir := t.TempDir() + "/job"
	command := `printf '%0100000d' 0; printf '%0100000d' 0 >&2; exit 7`
	run := exec.CommandContext(t.Context(), "/bin/sh", "-c", superviseCommand, "test", dir, "/bin/sh", command, "16", "17")
	if err := run.Run(); err != nil {
		t.Fatal(err)
	}
	read := exec.CommandContext(t.Context(), "/bin/sh", "-c", `test "$(cat "$1/status")" = 7 || exit 1
`+readCommandOutput, "test", dir)
	if out, err := read.CombinedOutput(); string(out) != "" || read.ProcessState.ExitCode() != 124 {
		t.Fatal(string(out), err)
	}
}
