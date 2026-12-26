// Package config parses trusted operator configuration and untrusted incident assignments.
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"gopkg.in/yaml.v3"
)

const maxFile = 1 << 20
const defaultAPIKeyEnv = "OPENAI_API_KEY"

var envRE = regexp.MustCompile("^[A-Z_][A-Z0-9_]*$")

type Agent struct {
	Role, Model, Instructions, Endpoint string
	APIKeyEnv                           string `yaml:"api_key_env"`
	AllowLoopbackHTTP                   bool   `yaml:"allow_loopback_http"`
}

type ScratchMiB int64

func (v *ScratchMiB) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag != "!!int" {
		return errors.New("scratch size must be a whole number of MiB")
	}
	return node.Decode((*int64)(v))
}

type Environment struct {
	Image, User, Workspace, Shell, Network string
	Tools, Packages                        []string
	WorkspaceScratchMiB                    *ScratchMiB `yaml:"workspace_scratch_mib"`
	TmpScratchMiB                          *ScratchMiB `yaml:"tmp_scratch_mib"`
}
type Limits struct {
	Timeout        time.Duration
	MaxIterations  int `yaml:"max_iterations"`
	MaxTokens      int `yaml:"max_tokens"`
	MaxOutputBytes int `yaml:"max_output_bytes"`
}
type Credential struct{ Env map[string]string }
type Memory struct{ Driver, Path string }

type Config struct {
	Version         int
	Sentinel        contract.SentinelMode
	Agent           Agent
	Environment     Environment
	Repositories    []contract.Repository
	Credentials     map[string]Credential
	Permissions     struct{ Mode string }
	Limits          Limits
	Memory          Memory
	Output          struct{ Format, Directory string }
	InstructionText string `yaml:"-"`
}

func read(path string) ([]byte, error) {
	// O_NONBLOCK prevents a FIFO without a writer from hanging validation.
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	s, e := f.Stat()
	if e != nil || !s.Mode().IsRegular() {
		return nil, errors.New("expected regular file")
	}
	b, e := io.ReadAll(io.LimitReader(f, maxFile+1))
	if len(b) > maxFile {
		return nil, errors.New("file exceeds 1 MiB limit")
	}
	return b, e
}

func loadDocument(path string, target any) error {
	b, e := read(path)
	if e != nil {
		return e
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	var trailing any
	if d.Decode(target) != nil || d.Decode(&trailing) != io.EOF {
		return errors.New("invalid YAML configuration: expected one document matching schema")
	}
	return nil
}

func resolve(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(filepath.Dir(base), path)
}

func Load(path string) (Config, error) {
	var c Config
	path, e := filepath.Abs(path)
	if e != nil {
		return c, e
	}
	if e = loadDocument(path, &c); e != nil {
		return c, e
	}
	if e = c.validate(); e != nil {
		return c, e
	}
	c.Agent.Instructions = resolve(path, c.Agent.Instructions)
	c.Memory.Path = resolve(path, c.Memory.Path)
	c.Output.Directory = resolve(path, c.Output.Directory)
	instructions, e := read(c.Agent.Instructions)
	if e != nil {
		return c, fmt.Errorf("instructions: %w", e)
	}
	if len(bytes.TrimSpace(instructions)) == 0 || bytes.Contains(instructions, []byte("<!-- incident-harness-contributor-instructions -->")) {
		return c, errors.New("empty prompt or agent.instructions points to contributor instructions")
	}
	c.InstructionText = string(instructions)
	return c, nil
}

// Recovery must work even if the original prompt or image is unavailable.
func LoadMemory(path string) (Memory, error) {
	var c struct {
		Version int
		Memory  Memory
		Launch  map[string]any `yaml:",inline"`
	}
	if err := loadDocument(path, &c); err != nil {
		return Memory{}, err
	}
	if c.Version != 1 || c.Memory.Driver != contract.StorageDriverSQLite || c.Memory.Path == "" {
		return Memory{}, errors.New("expected v1 SQLite memory configuration")
	}
	var err error
	c.Memory.Path, err = filepath.Abs(resolve(path, c.Memory.Path))
	return c.Memory, err
}

func (c *Config) validate() error {
	c.Sentinel = cmp.Or(c.Sentinel, contract.SentinelAuto)
	a, env, l := &c.Agent, &c.Environment, &c.Limits
	a.APIKeyEnv = cmp.Or(a.APIKeyEnv, defaultAPIKeyEnv)
	switch err := c.Sentinel.Validate(); {
	case err != nil:
		return err
	case c.Version != 1 || c.Permissions.Mode != "read-only":
		return errors.New("expected version 1 with read-only permissions")
	case strings.TrimSpace(a.Model) == "" || a.Instructions == "" || !envRE.MatchString(a.APIKeyEnv):
		return errors.New("invalid agent model, instructions or api_key_env")
	case c.Memory.Driver != contract.StorageDriverSQLite || c.Memory.Path == "" || c.Output.Format != "markdown" || c.Output.Directory == "":
		return errors.New("sqlite memory path and markdown output directory required")
	case l.Timeout <= 0 || l.MaxIterations < 1 || l.MaxTokens < 0:
		return errors.New("invalid timeout, iteration or token limit")
	case env.Workspace == "":
		return errors.New("environment.workspace must be /workspace")
	case env.Shell == "":
		return errors.New("environment.shell must be /bin/bash or /bin/sh")
	case env.WorkspaceScratchMiB != nil && *env.WorkspaceScratchMiB == 0:
		return errors.New("environment.workspace_scratch_mib must be positive")
	case env.TmpScratchMiB != nil && *env.TmpScratchMiB == 0:
		return errors.New("environment.tmp_scratch_mib must be positive")
	case a.Endpoint != "" && !contract.ValidEndpoint(a.Endpoint, a.AllowLoopbackHTTP):
		return errors.New("invalid agent.endpoint")
	}
	spec, err := c.ResolveWorkerSpec(nil)
	if err != nil {
		return err
	}
	env.User, env.Network, l.MaxOutputBytes = spec.User, spec.Network, spec.MaxOutputBytes
	if spec.User == contract.WorkerUserIncident {
		env.WorkspaceScratchMiB = new(ScratchMiB(spec.WorkspaceScratchMiB))
		env.TmpScratchMiB = new(ScratchMiB(spec.TmpScratchMiB))
	}
	return contract.ValidateWorkerSpec(spec)
}

func (c Config) WorkerSpec() contract.WorkerSpec {
	e := c.Environment
	return contract.DefaultWorkerSpec(contract.WorkerSpec{
		Image: e.Image, User: e.User, Workspace: e.Workspace, Shell: e.Shell, Network: e.Network,
		Tools: e.Tools, Packages: e.Packages, Repositories: c.Repositories, MaxOutputBytes: c.Limits.MaxOutputBytes,
		WorkspaceScratchMiB: int64(*cmp.Or(e.WorkspaceScratchMiB, new(ScratchMiB))),
		TmpScratchMiB:       int64(*cmp.Or(e.TmpScratchMiB, new(ScratchMiB))),
	})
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
	if !json.Valid(b) {
		return "", errors.New("invalid event JSON")
	}
	return "Untrusted incident event JSON:\n" + string(b), nil
}

func (c Config) TrustedInstructions() string {
	return "You are a " + cmp.Or(c.Agent.Role, "Senior DevOps Engineer") + ".\n\n" + c.InstructionText
}

// Only public fields may appear in the transcript without redaction.
var providers = map[string]struct{ public, private []string }{
	"aws": {strings.Fields("AWS_REGION AWS_DEFAULT_REGION"), strings.Fields("AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN")},
	"azure": {
		strings.Fields("AZURE_STORAGE_ACCOUNT AZURE_CLIENT_ID AZURE_TENANT_ID ARM_CLIENT_ID ARM_TENANT_ID ARM_SUBSCRIPTION_ID"),
		strings.Fields("AZURE_STORAGE_KEY AZURE_STORAGE_SAS_TOKEN AZURE_CLIENT_SECRET ARM_CLIENT_SECRET"),
	},
	"github":   {nil, strings.Fields("GH_TOKEN GITHUB_TOKEN")},
	"mongodb":  {[]string{"MONGODB_USERNAME"}, strings.Fields("MONGODB_URI MONGODB_PASSWORD")},
	"twilio":   {[]string{"TWILIO_ACCOUNT_SID"}, strings.Fields("TWILIO_API_KEY TWILIO_API_SECRET TWILIO_AUTH_TOKEN")},
	"postgres": {strings.Fields("PGHOST PGPORT PGDATABASE PGUSER PGSSLMODE"), []string{"PGPASSWORD"}},
}

// With nil lookup, validate references without accessing the host environment.
func (c Config) ResolveWorkerSpec(lookup func(string) (string, bool)) (contract.WorkerSpec, error) {
	w := c.WorkerSpec()
	w.Env = map[string]string{}
	for name, profile := range c.Credentials {
		allow, ok := providers[name]
		if !ok || len(profile.Env) == 0 {
			return contract.WorkerSpec{}, errors.New("unsupported or empty credential profile")
		}
		for dest, ref := range profile.Env {
			public := slices.Contains(allow.public, dest)
			if (!public && !slices.Contains(allow.private, dest)) || !envRE.MatchString(ref) || ref == c.Agent.APIKeyEnv || ref == defaultAPIKeyEnv {
				return contract.WorkerSpec{}, errors.New("invalid credential environment mapping")
			}
			if lookup == nil {
				continue
			}
			val, ok := lookup(ref)
			if !ok || val == "" || strings.ContainsAny(val, "\x00\r\n") {
				return contract.WorkerSpec{}, fmt.Errorf("missing or invalid credential reference %s", ref)
			}
			w.Env[dest] = val
			if public {
				w.PublicEnvKeys = append(w.PublicEnvKeys, dest)
			}
		}
	}
	return w, nil
}

func (c Config) ResolveRun() (contract.WorkerSpec, string, error) { return c.resolveRun(os.LookupEnv) }
func (c Config) resolveRun(lookup func(string) (string, bool)) (contract.WorkerSpec, string, error) {
	key, ok := lookup(c.Agent.APIKeyEnv)
	if !ok || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\x00\r\n") {
		return contract.WorkerSpec{}, "", errors.New("missing or invalid model API key")
	}
	spec, err := c.ResolveWorkerSpec(lookup)
	if err != nil {
		return contract.WorkerSpec{}, "", err
	}
	for _, value := range spec.Env {
		if contract.ContainsHostSecret(value, key) {
			return contract.WorkerSpec{}, "", errors.New("model API key cannot be supplied to worker")
		}
	}
	return spec, key, nil
}
