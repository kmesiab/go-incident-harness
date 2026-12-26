// Package config parses trusted operator configuration and untrusted incident assignments.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"gopkg.in/yaml.v3"
)

const (
	maxFile            = 1 << 20
	configVersion      = 1
	defaultAPIKeyEnv   = "OPENAI_API_KEY"
	permissionReadOnly = "read-only"
	outputMarkdown     = "markdown"
)

var envRE = regexp.MustCompile("^[A-Z_][A-Z0-9_]*$")

type Agent struct {
	Role              string `yaml:"role"`
	Model             string `yaml:"model"`
	Instructions      string `yaml:"instructions"`
	Endpoint          string `yaml:"endpoint"`
	APIKeyEnv         string `yaml:"api_key_env"`
	AllowLoopbackHTTP bool   `yaml:"allow_loopback_http"`
}

// ScratchMiB accepts only a YAML integer, not a fractional value silently
// rounded by the YAML decoder. Bounds are enforced by worker validation.
type ScratchMiB int64

func (v *ScratchMiB) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" {
		return errors.New("scratch size must be a whole number of MiB")
	}
	var n int64
	if err := node.Decode(&n); err != nil {
		return err
	}
	*v = ScratchMiB(n)
	return nil
}

type Environment struct {
	Image               string      `yaml:"image"`
	User                string      `yaml:"user"`
	Workspace           string      `yaml:"workspace"`
	Shell               string      `yaml:"shell"`
	Network             string      `yaml:"network"`
	Tools               []string    `yaml:"tools"`
	Packages            []string    `yaml:"packages"`
	WorkspaceScratchMiB *ScratchMiB `yaml:"workspace_scratch_mib"`
	TmpScratchMiB       *ScratchMiB `yaml:"tmp_scratch_mib"`
}
type Limits struct {
	Timeout        time.Duration `yaml:"timeout"`
	MaxIterations  int           `yaml:"max_iterations"`
	MaxTokens      int           `yaml:"max_tokens"`
	MaxOutputBytes int           `yaml:"max_output_bytes"`
}
type Memory struct {
	Driver string `yaml:"driver"`
	Path   string `yaml:"path"`
}

type Config struct {
	Version      int                   `yaml:"version"`
	Sentinel     contract.SentinelMode `yaml:"sentinel"`
	Agent        Agent                 `yaml:"agent"`
	Environment  Environment           `yaml:"environment"`
	Repositories []contract.Repository `yaml:"repositories"`
	Credentials  map[string]Credential `yaml:"credentials"`
	Permissions  struct {
		Mode string `yaml:"mode"`
	} `yaml:"permissions"`
	Limits Limits `yaml:"limits"`
	Memory Memory `yaml:"memory"`
	Output struct {
		Format    string `yaml:"format"`
		Directory string `yaml:"directory"`
	} `yaml:"output"`
	InstructionText string `yaml:"-"`
}

const contributorInstructionsMarker = "<!-- incident-harness-contributor-instructions -->"

func read(path string) ([]byte, error) {
	// Reject special files before opening: a FIFO can otherwise block waiting
	// for a writer before the descriptor can be checked.
	before, e := os.Stat(path)
	if e != nil {
		return nil, e
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("expected regular file")
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	s, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !s.Mode().IsRegular() {
		return nil, errors.New("expected regular file")
	}
	b, e := io.ReadAll(io.LimitReader(f, maxFile+1))
	if e != nil {
		return nil, e
	}
	if len(b) > maxFile {
		return nil, errors.New("file exceeds 1 MiB limit")
	}
	return b, nil
}

// loadDocument decodes one YAML document against the caller's schema.
func loadDocument(path string, target any) error {
	b, e := read(path)
	if e != nil {
		return e
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if e = d.Decode(target); e != nil {
		return errors.New("invalid YAML configuration (unknown field, duplicate key, or invalid type)")
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return errors.New("expected exactly one YAML document")
	}
	return nil
}

// Load validates all launch configuration, including execution permissions and identity.
func Load(path string) (Config, error) {
	var c Config
	if e := loadDocument(path, &c); e != nil {
		return c, e
	}
	if e := c.validate(); e != nil {
		return c, e
	}
	base, e := filepath.Abs(filepath.Dir(path))
	if e != nil {
		return c, e
	}
	resolve := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(base, p)
	}
	c.Agent.Instructions = resolve(c.Agent.Instructions)
	c.Memory.Path = resolve(c.Memory.Path)
	c.Output.Directory = resolve(c.Output.Directory)
	instructions, e := read(c.Agent.Instructions)
	if e != nil {
		return c, fmt.Errorf("instructions: %w", e)
	}
	if len(bytes.TrimSpace(instructions)) == 0 {
		return c, errors.New("empty instructions")
	}
	if bytes.Contains(instructions, []byte(contributorInstructionsMarker)) {
		return c, errors.New("agent.instructions points to contributor instructions; use prompts/incident.md or a custom runtime prompt")
	}
	c.InstructionText = string(instructions)
	return c, nil
}

// LoadMemory reads only the SQLite configuration needed to recover a run.
// Recovery must not depend on a still-valid prompt or worker configuration.
func LoadMemory(path string) (Memory, error) {
	var c struct {
		Version int    `yaml:"version"`
		Memory  Memory `yaml:"memory"`
		// Decode launch fields as generic YAML to reject duplicate keys even
		// in ignored mappings, without applying launch-specific types.
		Launch map[string]any `yaml:",inline"`
	}
	if err := loadDocument(path, &c); err != nil {
		return Memory{}, err
	}
	if c.Version != configVersion {
		return Memory{}, errors.New("unsupported configuration version")
	}
	if c.Memory.Driver != contract.StorageDriverSQLite || c.Memory.Path == "" {
		return Memory{}, errors.New("sqlite memory path required")
	}
	if !filepath.IsAbs(c.Memory.Path) {
		resolved, err := filepath.Abs(filepath.Join(filepath.Dir(path), c.Memory.Path))
		if err != nil {
			return Memory{}, err
		}
		c.Memory.Path = resolved
	}
	return c.Memory, nil
}

func (c *Config) validate() error {
	if c.Sentinel == "" {
		c.Sentinel = contract.SentinelAuto
	}
	if err := c.Sentinel.Validate(); err != nil {
		return err
	}
	if c.Version != configVersion {
		return errors.New("unsupported configuration version")
	}
	if strings.TrimSpace(c.Agent.Model) == "" || c.Agent.Instructions == "" {
		return errors.New("agent.model and agent.instructions required")
	}
	if c.Agent.APIKeyEnv == "" {
		c.Agent.APIKeyEnv = defaultAPIKeyEnv
	}
	if !envRE.MatchString(c.Agent.APIKeyEnv) {
		return errors.New("invalid agent.api_key_env")
	}
	if c.Agent.Endpoint != "" {
		u, e := url.Parse(c.Agent.Endpoint)
		if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.Opaque != "" || u.Path == "" {
			return errors.New("invalid agent.endpoint")
		}
		if u.Scheme != "https" && !(c.Agent.AllowLoopbackHTTP && u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
			return errors.New("agent.endpoint requires HTTPS")
		}
	}
	// YAML requires these fields explicitly; direct worker calls may use defaults.
	if c.Environment.Workspace == "" {
		return errors.New("environment.workspace must be /workspace")
	}
	if c.Environment.Shell == "" {
		return errors.New("environment.shell must be /bin/bash or /bin/sh")
	}
	// An explicit zero differs from omission, which selects the defaults.
	if c.Environment.WorkspaceScratchMiB != nil && *c.Environment.WorkspaceScratchMiB == 0 {
		return errors.New("environment.workspace_scratch_mib must be positive")
	}
	if c.Environment.TmpScratchMiB != nil && *c.Environment.TmpScratchMiB == 0 {
		return errors.New("environment.tmp_scratch_mib must be positive")
	}
	spec := contract.DefaultWorkerSpec(c.WorkerSpec())
	if err := contract.ValidateWorkerSpec(spec); err != nil {
		return err
	}
	c.Environment.User = spec.User
	c.Environment.Network = spec.Network
	if spec.User == contract.WorkerUserIncident {
		workspace, tmp := ScratchMiB(spec.WorkspaceScratchMiB), ScratchMiB(spec.TmpScratchMiB)
		c.Environment.WorkspaceScratchMiB, c.Environment.TmpScratchMiB = &workspace, &tmp
	}
	c.Limits.MaxOutputBytes = spec.MaxOutputBytes
	if err := c.validateCredentials(); err != nil {
		return err
	}
	if c.Permissions.Mode != permissionReadOnly {
		return errors.New("permissions.mode must be read-only")
	}
	if c.Limits.Timeout <= 0 || c.Limits.MaxIterations < 1 || c.Limits.MaxTokens < 0 {
		return errors.New("invalid limits: require positive timeout and iterations, and nonnegative tokens (0 disables cumulative token cutoff)")
	}
	if c.Memory.Driver != contract.StorageDriverSQLite || c.Memory.Path == "" || c.Output.Format != outputMarkdown || c.Output.Directory == "" {
		return errors.New("sqlite memory path and markdown output directory required")
	}
	return nil
}
func (c Config) WorkerSpec() contract.WorkerSpec {
	spec := contract.WorkerSpec{Image: c.Environment.Image, User: c.Environment.User, Workspace: c.Environment.Workspace, Shell: c.Environment.Shell, Network: c.Environment.Network, Tools: c.Environment.Tools, Packages: c.Environment.Packages, Repositories: c.Repositories, MaxOutputBytes: c.Limits.MaxOutputBytes}
	if c.Environment.WorkspaceScratchMiB != nil {
		spec.WorkspaceScratchMiB = int64(*c.Environment.WorkspaceScratchMiB)
	}
	if c.Environment.TmpScratchMiB != nil {
		spec.TmpScratchMiB = int64(*c.Environment.TmpScratchMiB)
	}
	return spec
}

func Assignment(path, task string) (string, error) {
	if (path == "") == (task == "") {
		return "", errors.New("exactly one of --event and --task required")
	}
	if task != "" {
		if len(task) > maxFile || strings.TrimSpace(task) == "" {
			return "", errors.New("invalid task")
		}
		return task, nil
	}
	b, e := read(path)
	if e != nil {
		return "", e
	}
	// This is opaque incident data, not operator configuration. Preserve the
	// original alert instead of forcing vendor payloads into a local schema.
	if !json.Valid(b) {
		return "", errors.New("invalid event JSON")
	}
	return "Untrusted incident event JSON:\n" + string(b), nil
}

// TrustedInstructions incorporates only operator-selected role and instruction text.
func (c Config) TrustedInstructions() string {
	role := c.Agent.Role
	if role == "" {
		role = "Senior DevOps Engineer"
	}
	return "You are a " + role + ".\n\n" + c.InstructionText
}
