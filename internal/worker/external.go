package worker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// containerInfo is the subset of docker container inspect output the harness reads.
type containerInfo struct {
	ID     string `json:"Id"`
	Image  string
	State  struct{ Running bool }
	Config struct {
		WorkingDir string
		User       string
	}
	HostConfig      struct{ NetworkMode string }
	NetworkSettings struct{ Networks map[string]json.RawMessage }
}

// attach uses a running container that someone else created and will remove.
// The harness runs commands in it and never stops, removes or reconfigures it.
func attach(ctx context.Context, s contract.WorkerSpec) (contract.Worker, error) {
	raw, err := checked(ctx, nil, "container", "inspect", "--format", "{{json .}}", s.Container)
	if err != nil {
		return nil, err
	}
	c, err := external(s, raw)
	if err != nil {
		return nil, err
	}
	if _, err = c.exec(ctx, c.spec.Workspace, c.spec.Shell, "-c", ":"); err != nil {
		return nil, errors.New("environment.shell is not runnable in environment.container")
	}
	return c, nil
}

func external(s contract.WorkerSpec, raw string) (*container, error) {
	var info containerInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil || len(info.ID) != 64 {
		return nil, errors.New("cannot read environment.container")
	}
	if !info.State.Running {
		return nil, errors.New("environment.container is not running")
	}
	s.Workspace = cmp.Or(info.Config.WorkingDir, "/")
	if !contract.ValidWorkspace(s.Workspace) {
		return nil, errors.New("environment.container working directory is not a clean absolute path")
	}
	user := info.Config.User
	if user == "" {
		user = "root (image default)"
	}
	network := "no network"
	if names := slices.Sorted(maps.Keys(info.NetworkSettings.Networks)); info.HostConfig.NetworkMode != "none" && len(names) > 0 {
		network = "Docker networks " + strings.Join(names, ", ")
	}
	return &container{
		name:            info.ID,
		spec:            s,
		external:        true,
		network:         network + " (managed outside the harness)",
		imageProvenance: "; existing container " + info.ID[:12] + " from image " + info.Image + ", user " + user,
		revisions:       map[string]string{},
	}, nil
}
