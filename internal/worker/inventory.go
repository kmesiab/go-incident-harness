package worker

import (
	"context"
	"sort"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func (c *container) Inventory(ctx context.Context) (contract.Inventory, error) {
	inv := contract.Inventory{Tools: map[string]string{}, Revisions: map[string]string{}, Access: append([]string{}, c.gaps...)}
	// Read the actual worker distribution without assuming a custom image is Debian.
	osRelease, err := c.execArgsLimit(ctx, contract.DefaultOutputBytes, c.spec.Workspace, c.spec.Shell, "-c", `if test -r /etc/os-release; then grep -m1 "^PRETTY_NAME=" /etc/os-release | cut -d= -f2-; fi`)
	if err != nil {
		return inv, err
	}
	distro := strings.Trim(strings.TrimSpace(osRelease.Stdout), `"`)
	if osRelease.ExitCode != 0 || osRelease.Truncated || distro == "" {
		distro = "Linux (distribution unverified)"
	}
	inv.Environment = distro + "; standard Unix CLI, shell " + c.spec.Shell + "; workspace " + c.spec.Workspace + "; network policy " + c.spec.Network + c.imageProvenance
	for k, v := range c.revisions {
		inv.Revisions[k] = v
	}
	for _, repo := range c.spec.Repositories {
		if _, checkedOut := c.revisions[repo.Name]; checkedOut && strings.TrimSpace(repo.Description) != "" {
			if inv.RepositoryDescriptions == nil {
				inv.RepositoryDescriptions = make(map[string]string)
			}
			inv.RepositoryDescriptions[repo.Name] = repo.Description
		}
	}
	for _, name := range c.spec.Tools {
		res, err := c.execArgsLimit(ctx, contract.DefaultOutputBytes, c.spec.Workspace, c.spec.Shell, "-c", `command -v -- "$1"`, "inventory", name)
		if err != nil {
			return inv, err
		}
		location := strings.TrimSpace(res.Stdout)
		if res.ExitCode != 0 || res.Truncated || location == "" {
			inv.Tools[name] = contract.ToolUnavailable
		} else {
			inv.Tools[name] = location
		}
	}
	for name := range c.spec.Env {
		inv.Access = append(inv.Access, "environment key configured: "+name+" (access unverified)")
	}
	sort.Strings(inv.Access)
	return inv, nil
}
