//go:build docker_integration

package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

func TestNonrootConfiguredScratchQuota(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	image := os.Getenv("BASE_IMAGE")
	if image == "" {
		image = "incident-worker:local"
	}
	w, err := worker.New().Provision(ctx, contract.WorkerSpec{
		Image: image, User: contract.WorkerUserIncident,
		WorkspaceScratchMiB: 96, TmpScratchMiB: 48,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	// Report real filesystem capacities without writing or filling the scratch volumes.
	result := run(t, ctx, w, `set -eu
test "$(id -u)" = 10001
df -Pk /workspace | awk 'NR == 2 { print $2 }'
df -Pk /tmp | awk 'NR == 2 { print $2 }'`)
	if result.Stdout != "98304\n49152\n" {
		t.Fatalf("actual tmpfs capacities (KiB): %q; want 98304 and 49152", result.Stdout)
	}
}
