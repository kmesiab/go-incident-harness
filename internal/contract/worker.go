package contract

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	DefaultWorkspaceScratchMiB int64 = 512
	DefaultTmpScratchMiB       int64 = 128
	// MaxScratchMiB is a representation limit, not a resource allocation
	// policy: converting whole MiB to bytes must fit a signed 64-bit value.
	MaxScratchMiB int64 = (1<<63 - 1) / (1 << 20)
)

var (
	workerName  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	workerRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	safeEnv     = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	safeImage   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,511}$`)
	safeTool    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,63}$`)
)

// ValidateWorkerSpec checks worker settings without infrastructure access.
// An omitted optional field uses the same defaults at either entry point.
func ValidateWorkerSpec(s WorkerSpec) error {
	s = DefaultWorkerSpec(s)
	if s.User != WorkerUserRoot && s.User != WorkerUserIncident {
		return errors.New("environment.user must be root or incident")
	}
	if s.User == WorkerUserRoot {
		if s.WorkspaceScratchMiB != 0 || s.TmpScratchMiB != 0 {
			return errors.New("scratch quotas are supported only for environment.user: incident")
		}
	} else {
		if s.WorkspaceScratchMiB <= 0 || s.WorkspaceScratchMiB > MaxScratchMiB {
			return errors.New("environment.workspace_scratch_mib must be positive and representable in bytes")
		}
		if s.TmpScratchMiB <= 0 || s.TmpScratchMiB > MaxScratchMiB {
			return errors.New("environment.tmp_scratch_mib must be positive and representable in bytes")
		}
	}
	if err := ValidatePackages(s.Packages); err != nil {
		return err
	}
	if !safeImage.MatchString(s.Image) {
		return errors.New("invalid environment.image")
	}
	if s.Workspace != WorkerWorkspace {
		return errors.New("environment.workspace must be /workspace")
	}
	if s.Shell != WorkerShell && s.Shell != "/bin/sh" {
		return errors.New("environment.shell must be /bin/bash or /bin/sh")
	}
	if s.Network != NetworkNone && (!workerName.MatchString(s.Network) || s.Network == NetworkHost || s.Network == NetworkBridge || s.Network == NetworkDefault) {
		return errors.New("environment.network must be none or operator-provisioned diagnostic network")
	}
	if s.RunID != "" && !workerRunID.MatchString(s.RunID) {
		return errors.New("invalid run ID")
	}
	if s.MaxOutputBytes < 1 {
		return errors.New("max_output_bytes must be positive")
	}
	for key, value := range s.Env {
		if strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_") || !safeEnv.MatchString(key) || strings.ContainsAny(value, "\x00\r\n") {
			return errors.New("invalid worker environment entry")
		}
		switch key {
		case "PATH", "HOME", "SHELL", "BASH_ENV", "ENV", "LD_PRELOAD", "LD_LIBRARY_PATH", "GIT_CONFIG_COUNT", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_GLOBAL":
			return fmt.Errorf("reserved worker environment key %s", key)
		}
	}
	seen := map[string]bool{}
	for _, r := range s.Repositories {
		if !workerName.MatchString(r.Name) || seen[r.Name] {
			return errors.New("invalid or duplicate repository name")
		}
		seen[r.Name] = true
		if err := ValidateRepositorySource(r); err != nil {
			return err
		}
	}
	seen = map[string]bool{}
	for _, t := range s.Tools {
		if !safeTool.MatchString(t) || seen[t] {
			return errors.New("invalid or duplicate required tool")
		}
		seen[t] = true
	}
	return nil
}

// DefaultWorkerSpec fills omitted optional fields without changing explicit values.
func DefaultWorkerSpec(spec WorkerSpec) WorkerSpec {
	if spec.User == "" {
		spec.User = WorkerUserIncident
	}
	if spec.Workspace == "" {
		spec.Workspace = WorkerWorkspace
	}
	if spec.Shell == "" {
		spec.Shell = WorkerShell
	}
	if spec.Network == "" {
		spec.Network = NetworkNone
	}
	if spec.MaxOutputBytes == 0 {
		spec.MaxOutputBytes = DefaultOutputBytes
	}
	if spec.User == WorkerUserIncident {
		if spec.WorkspaceScratchMiB == 0 {
			spec.WorkspaceScratchMiB = DefaultWorkspaceScratchMiB
		}
		if spec.TmpScratchMiB == 0 {
			spec.TmpScratchMiB = DefaultTmpScratchMiB
		}
	}
	return spec
}
