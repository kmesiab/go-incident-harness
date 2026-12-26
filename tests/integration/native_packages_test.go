//go:build docker_integration

package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

// Provision literal extra packages through the selected image's native
// package manager. Git is added automatically; no model runs.
func TestNativeExtraPackages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for _, tc := range []struct {
		image, extra, executable string
	}{
		{"debian:bookworm-slim", "g++", "g++"},
		{"alpine:3.22", "gawk", "gawk"},
	} {
		t.Run(tc.extra, func(t *testing.T) {
			docker(t, ctx, "pull", tc.image)
			docker(t, ctx, "run", "--rm", "--network", "none", "--entrypoint", "/bin/sh", tc.image, "-ec", "! command -v "+tc.executable)
			w, err := worker.New().Provision(ctx, contract.WorkerSpec{
				Image: tc.image, Shell: "/bin/sh", User: contract.WorkerUserRoot,
				Packages: []string{tc.extra},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := w.Close(); err != nil {
					t.Error(err)
				}
			}()
			inv, err := w.Inventory(ctx)
			if err != nil || !strings.Contains(inv.Environment, "operator-approved packages: "+tc.extra) {
				t.Fatalf("missing extra package provenance: %+v %v", inv, err)
			}
			run(t, ctx, w, "git --version; "+tc.executable+" --version")
		})
	}
}
