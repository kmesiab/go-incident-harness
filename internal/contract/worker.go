package contract

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"
)

const (
	DefaultWorkspaceScratchMiB int64 = 512
	DefaultTmpScratchMiB       int64 = 128
	MaxScratchMiB              int64 = (1<<63 - 1) / (1 << 20)
)

var (
	escape      = regexp.MustCompile(`%[0-9a-fA-F]{2}`)
	packageName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9+._-]{0,126}[A-Za-z0-9+._])?$`)
	workerName  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	workerRunID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	safeEnv     = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	safeImage   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,511}$`)
	safeTool    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,63}$`)
)

func ValidateWorkerSpec(s WorkerSpec) error {
	s = DefaultWorkerSpec(s)
	switch {
	case s.User != WorkerUserRoot && s.User != WorkerUserIncident:
		return errors.New("environment.user must be root or incident")
	case s.User == WorkerUserRoot && (s.WorkspaceScratchMiB != 0 || s.TmpScratchMiB != 0):
		return errors.New("scratch quotas are supported only for environment.user: incident")
	case s.WorkspaceScratchMiB < 0 || s.WorkspaceScratchMiB > MaxScratchMiB:
		return errors.New("invalid environment.workspace_scratch_mib")
	case s.TmpScratchMiB < 0 || s.TmpScratchMiB > MaxScratchMiB:
		return errors.New("invalid environment.tmp_scratch_mib")
	case !safeImage.MatchString(s.Image):
		return errors.New("invalid environment.image")
	case s.Workspace != WorkerWorkspace:
		return errors.New("environment.workspace must be /workspace")
	case s.Shell != WorkerShell && s.Shell != "/bin/sh":
		return errors.New("environment.shell must be /bin/bash or /bin/sh")
	case !workerName.MatchString(s.Network) || s.Network == NetworkHost || s.Network == NetworkBridge || s.Network == NetworkDefault:
		return errors.New("environment.network must be none or operator-provisioned diagnostic network")
	case s.RunID != "" && !workerRunID.MatchString(s.RunID):
		return errors.New("invalid run ID")
	case s.MaxOutputBytes < 1:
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
	return errors.Join(checkNames(s.Tools, safeTool, "required tool"), ValidatePackages(s.Packages))
}

func DefaultWorkerSpec(s WorkerSpec) WorkerSpec {
	s.User = cmp.Or(s.User, WorkerUserIncident)
	s.Workspace = cmp.Or(s.Workspace, WorkerWorkspace)
	s.Shell = cmp.Or(s.Shell, WorkerShell)
	s.Network = cmp.Or(s.Network, NetworkNone)
	s.MaxOutputBytes = cmp.Or(s.MaxOutputBytes, DefaultOutputBytes)
	if s.User == WorkerUserIncident {
		s.WorkspaceScratchMiB = cmp.Or(s.WorkspaceScratchMiB, DefaultWorkspaceScratchMiB)
		s.TmpScratchMiB = cmp.Or(s.TmpScratchMiB, DefaultTmpScratchMiB)
	}
	return s
}

func ValidatePackages(packages []string) error {
	return checkNames(packages, packageName, "environment.packages package name")
}

func checkNames(names []string, allowed *regexp.Regexp, label string) error {
	seen := map[string]bool{}
	for _, name := range names {
		if !allowed.MatchString(name) || seen[name] {
			return fmt.Errorf("invalid or duplicate %s", label)
		}
		seen[name] = true
	}
	return nil
}

func ValidEndpoint(endpoint string, allowLoopback bool) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.Opaque != "" || u.Path == "" {
		return false
	}
	return u.Scheme == "https" || (allowLoopback && u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())
}

func ValidateRepositorySource(r Repository) error {
	u, err := url.Parse(r.URL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(r.URL, "\x00\r\n") {
		return errors.New("invalid repository URL")
	}
	local := u.Scheme == "file" && u.Host == "" && path.IsAbs(u.Path) && path.Clean(u.Path) == u.Path && !strings.ContainsAny(u.Path, "\x00\r\n")
	if !local && !(u.Scheme == "https" && u.Hostname() != "") {
		return errors.New("repository URL requires credential-free HTTPS or absolute file URL")
	}
	if strings.HasPrefix(r.Revision, "-") || strings.ContainsAny(r.Revision, "\x00 \t\r\n") {
		return errors.New("invalid repository revision")
	}
	return nil
}

// Decode individual escapes so unrelated literal percent signs remain intact.
func ContainsHostSecret(value, secret string) bool {
	if strings.Contains(value, secret) {
		return secret != ""
	}
	decoded := escape.ReplaceAllStringFunc(value, func(v string) string {
		b, _ := url.PathUnescape(v)
		return b
	})
	return strings.Contains(decoded, secret)
}
