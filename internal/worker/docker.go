// Package worker provisions an isolated disposable Docker CLI workstation.
// The operator must configure a trusted Docker daemon, image and network;
// Docker network selection is not a substitute for egress ACLs. Read-only
// provider permissions are external to this layer. Workload secrets passed as
// environment variables are visible to worker code and daemon administrators.
// On abrupt host termination (SIGKILL or daemon outage), use the worker label
// to identify and remove an orphan: docker ps -a --filter label=incident.harness.worker=true.
// Explicitly revoke external credentials independently of container cleanup.
package worker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Docker uses the Docker CLI rather than a privileged engine inside the worker.
type Docker struct{}

func New() *Docker { return &Docker{} }

// Provision owns worker setup and cleanup until ownership transfers to the caller.
func (d *Docker) Provision(ctx context.Context, spec contract.WorkerSpec) (_ contract.Worker, err error) {
	if err := contract.ValidateWorkerSpec(spec); err != nil {
		return nil, err
	}
	spec = contract.DefaultWorkerSpec(spec)
	if _, err := exec.LookPath(dockerCLI); err != nil {
		return nil, fmt.Errorf("docker CLI unavailable: %w", err)
	}
	if err := validateNetwork(ctx, spec.Network); err != nil {
		return nil, err
	}
	uid := "10001"
	if spec.User == contract.WorkerUserRoot {
		uid = "0"
	}
	image, provenance, err := prepareImage(ctx, spec.Image, spec.Packages, uid, spec.RunID)
	if err != nil {
		return nil, err
	}
	spec.Image = image
	name, err := newContainerName("incident-")
	if err != nil {
		return nil, err
	}
	c := &container{name: name, spec: spec, revisions: map[string]string{}, imageProvenance: provenance}
	defer func() {
		if err != nil {
			err = errors.Join(err, c.Close())
		}
	}()
	if err := c.start(ctx, uid); err != nil {
		return nil, err
	}
	if err := c.initialize(ctx); err != nil {
		return nil, err
	}
	if err := c.checkoutRepositories(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func validateNetwork(ctx context.Context, network string) error {
	// Inspect names, not just string patterns: host-network IDs can otherwise
	// bypass a reserved alias check.
	if network != contract.NetworkNone {
		res, err := docker(ctx, contract.DefaultOutputBytes, "network", "inspect", "--format", "{{.Name}} {{.Driver}}", network)
		fields := strings.Fields(res.Stdout)
		if err != nil || res.ExitCode != 0 || len(fields) != 2 || fields[0] != network || fields[1] == contract.NetworkHost || fields[1] == "null" || fields[0] == contract.NetworkBridge || fields[0] == contract.NetworkHost || fields[0] == contract.NetworkNone {
			return errors.New("operator-managed network is unavailable or unsafe")
		}
	}
	return nil
}

var _ contract.Environment = (*Docker)(nil)
