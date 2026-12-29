package worker

import (
	"os"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Set INCIDENT_TEST_CONTAINER to a running container to exercise attach,
// Exec, Inventory and Close against real Docker.
func TestAttachLive(t *testing.T) {
	name := os.Getenv("INCIDENT_TEST_CONTAINER")
	if name == "" {
		t.Skip("INCIDENT_TEST_CONTAINER not set")
	}
	w, err := (&Docker{}).Provision(t.Context(), contract.WorkerSpec{WorkerSettings: contract.WorkerSettings{Container: name, Shell: "/bin/sh"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Exec(t.Context(), contract.Command{Shell: "echo attached; exit 3"})
	if err != nil || strings.TrimSpace(r.Stdout) != "attached" || r.ExitCode != 3 {
		t.Fatalf("exec %+v %v", r, err)
	}
	inv, err := w.Inventory(t.Context())
	if err != nil || !strings.Contains(inv.Environment, "managed outside the harness") {
		t.Fatalf("inventory %+v %v", inv, err)
	}
	t.Log(inv.Environment)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if out, err := checked(t.Context(), nil, "container", "inspect", "--format", "{{.State.Running}}", name); err != nil || out != "true" {
		t.Fatalf("container not left running after Close: %q %v", out, err)
	}
}
