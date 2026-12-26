package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Credential maps provider-specific environment variable names to trusted
// operator host environment names. Values are resolved only for a run.
type Credential struct {
	Env map[string]string `yaml:"env"`
}

var providers = map[string]map[string]bool{
	"aws": keys(
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"AWS_REGION",
		"AWS_DEFAULT_REGION",
	),
	"azure": keys(
		"AZURE_STORAGE_ACCOUNT",
		"AZURE_STORAGE_KEY",
		"AZURE_STORAGE_SAS_TOKEN",
		"AZURE_CLIENT_ID",
		"AZURE_CLIENT_SECRET",
		"AZURE_TENANT_ID",
		"ARM_CLIENT_ID",
		"ARM_CLIENT_SECRET",
		"ARM_TENANT_ID",
		"ARM_SUBSCRIPTION_ID",
	),
	"github": keys(
		"GH_TOKEN",
		"GITHUB_TOKEN",
	),
	"mongodb": keys(
		"MONGODB_URI",
		"MONGODB_USERNAME",
		"MONGODB_PASSWORD",
	),
	"twilio": keys(
		"TWILIO_ACCOUNT_SID",
		"TWILIO_API_KEY",
		"TWILIO_API_SECRET",
		"TWILIO_AUTH_TOKEN",
	),
	"postgres": keys(
		"PGHOST",
		"PGPORT",
		"PGDATABASE",
		"PGUSER",
		"PGPASSWORD",
		"PGSSLMODE",
	),
}

// These provider fields are configuration metadata, not authentication secrets.
// Classify only explicit known names; every other environment value is private
// by default, including connection strings, tokens, keys and passwords.
var publicEnvKeys = keys(
	"AWS_REGION",
	"AWS_DEFAULT_REGION",
	"AZURE_STORAGE_ACCOUNT",
	"AZURE_CLIENT_ID",
	"AZURE_TENANT_ID",
	"ARM_CLIENT_ID",
	"ARM_TENANT_ID",
	"ARM_SUBSCRIPTION_ID",
	"MONGODB_USERNAME",
	"TWILIO_ACCOUNT_SID",
	"PGHOST",
	"PGPORT",
	"PGDATABASE",
	"PGUSER",
	"PGSSLMODE",
)

func keys(values ...string) map[string]bool {
	m := map[string]bool{}
	for _, v := range values {
		m[v] = true
	}
	return m
}
func (c Config) validateCredentials() error {
	seen := map[string]bool{}
	for name, profile := range c.Credentials {
		allow, ok := providers[name]
		if !ok {
			return fmt.Errorf("unsupported credential provider %q", name)
		}
		if len(profile.Env) == 0 {
			return fmt.Errorf("empty credential profile %q", name)
		}
		for dest, ref := range profile.Env {
			if !allow[dest] || !envRE.MatchString(ref) || ref == c.Agent.APIKeyEnv || ref == defaultAPIKeyEnv || seen[dest] {
				return errors.New("invalid credential environment mapping")
			}
			seen[dest] = true
		}
	}
	return nil
}

// ResolveWorkerSpec fails closed before provisioning if any explicitly configured
// credential reference is unset. It never copies unrelated environment entries.
func (c Config) ResolveWorkerSpec(lookup func(string) (string, bool)) (contract.WorkerSpec, error) {
	w := c.WorkerSpec()
	if err := c.validateCredentials(); err != nil {
		return w, err
	}
	w.Env = map[string]string{}
	for _, profile := range c.Credentials {
		for dest, ref := range profile.Env {
			val, ok := lookup(ref)
			if !ok || val == "" {
				return w, fmt.Errorf("missing credential environment reference %s", ref)
			}
			if strings.ContainsAny(val, "\x00\r\n") {
				return w, errors.New("invalid credential environment value")
			}
			w.Env[dest] = val
			if publicEnvKeys[dest] {
				w.PublicEnvKeys = append(w.PublicEnvKeys, dest)
			}
		}
	}
	return w, nil
}

// ResolveRun resolves host-only model authentication and worker credentials together.
// The model key is never allowed to appear in the worker environment.
// Load and validation do not need credentials; only an actual run resolves them.
func (c Config) ResolveRun() (contract.WorkerSpec, string, error) {
	return c.resolveRun(os.LookupEnv)
}

func (c Config) resolveRun(lookup func(string) (string, bool)) (contract.WorkerSpec, string, error) {
	key, ok := lookup(c.Agent.APIKeyEnv)
	if !ok || strings.TrimSpace(key) == "" {
		return contract.WorkerSpec{}, "", errors.New("model API key environment variable not set")
	}
	if strings.ContainsAny(key, "\x00\r\n") {
		return contract.WorkerSpec{}, "", errors.New("invalid model API key")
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
