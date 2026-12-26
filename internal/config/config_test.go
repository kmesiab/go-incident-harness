package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const valid = `version: 1
agent:
  model: test
  instructions: AGENTS.md
environment:
  image: incident-worker:local
  workspace: /workspace
  shell: /bin/bash
  network: none
  tools: [git]
permissions: {mode: read-only}
limits: {timeout: 30m, max_iterations: 10, max_tokens: 1000}
memory: {driver: sqlite, path: data/run.db}
output: {format: markdown, directory: reports}
`

func fixture(t *testing.T, s string) string {
	t.Helper()
	d := t.TempDir()
	if e := os.WriteFile(filepath.Join(d, "AGENTS.md"), []byte("trusted instructions"), 0600); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(d, "harness.yaml")
	if e := os.WriteFile(p, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
	return p
}
func TestLoad(t *testing.T) {
	p := fixture(t, valid)
	c, e := Load(p)
	if e != nil {
		t.Fatal(e)
	}
	if c.Limits.Timeout != 30*time.Minute || c.Limits.MaxOutputBytes != 262144 || c.Agent.APIKeyEnv != "OPENAI_API_KEY" || c.InstructionText != "trusted instructions" || c.Memory.Path != filepath.Join(filepath.Dir(p), "data/run.db") {
		t.Fatalf("%+v", c)
	}
	if len(c.WorkerSpec().Env) != 0 {
		t.Fatal("implicit environment")
	}
}
func TestWorkerUserDefaultsToNonroot(t *testing.T) {
	for _, tc := range []struct {
		user string
		want string
	}{
		{"", contract.WorkerUserIncident},
		{"incident", contract.WorkerUserIncident},
		{"root", contract.WorkerUserRoot},
	} {
		input := valid
		if tc.user != "" {
			input = strings.Replace(input, "environment:\n", "environment:\n  user: "+tc.user+"\n", 1)
		}
		c, err := Load(fixture(t, input))
		if err != nil {
			t.Fatal(err)
		}
		if c.WorkerSpec().User != tc.want {
			t.Errorf("user %q: got %s, want %s", tc.user, c.WorkerSpec().User, tc.want)
		}
	}
}
func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"unknown":        valid + "typo: true\n",
		"write":          strings.Replace(valid, "read-only", "read-write", 1),
		"host":           strings.Replace(valid, "network: none", "network: host", 1),
		"credential":     valid + "credentials: {aws: {profile: prod}}\n",
		"duplicate":      valid + "version: 1\n",
		"multi":          valid + "---\nversion: 1\n",
		"embedded":       valid + "repositories: [{name: a, url: 'https://user:secret@example.com/repo'}]\n",
		"untrusted_http": strings.Replace(valid, "model: test", "model: test\n  endpoint: http://example.com/api", 1),
		"limit":          strings.Replace(valid, "max_iterations: 10", "max_iterations: 0", 1),
	}
	for n, s := range cases {
		t.Run(n, func(t *testing.T) {
			if _, e := Load(fixture(t, s)); e == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}
func TestLoadMemoryIgnoresLaunchTypes(t *testing.T) {
	for _, input := range []string{
		strings.Replace(valid, "image: incident-worker:local", "image: []", 1),
		strings.Replace(valid, "timeout: 30m", "timeout: {bad: []}", 1),
		"version: 1\nmemory: {driver: sqlite, path: data/run.db}\nunknown_launch: [broken, values]\n",
	} {
		p := fixture(t, input)
		if _, err := Load(p); err == nil {
			t.Fatal("launch accepted invalid configuration")
		}
		m, err := LoadMemory(p)
		if err != nil || m.Driver != contract.StorageDriverSQLite || m.Path != filepath.Join(filepath.Dir(p), "data/run.db") {
			t.Fatalf("recovery did not load SQLite config: %+v %v", m, err)
		}
	}
}

func TestLoadMemoryRejectsInvalidRecoveryDocument(t *testing.T) {
	cases := map[string]string{
		"version":            strings.Replace(valid, "version: 1", "version: 2", 1),
		"missing-version":    strings.Replace(valid, "version: 1\n", "", 1),
		"version-type":       strings.Replace(valid, "version: 1", "version: []", 1),
		"driver":             strings.Replace(valid, "driver: sqlite", "driver: postgres", 1),
		"memory-type":        strings.Replace(valid, "memory: {driver: sqlite, path: data/run.db}", "memory: []", 1),
		"path-type":          strings.Replace(valid, "path: data/run.db", "path: []", 1),
		"missing-path":       strings.Replace(valid, ", path: data/run.db", "", 1),
		"unknown-memory":     strings.Replace(valid, "driver: sqlite", "driver: sqlite, typo: true", 1),
		"duplicate-root":     valid + "version: 1\n",
		"duplicate-memory":   strings.Replace(valid, "driver: sqlite", "driver: sqlite, driver: sqlite", 1),
		"duplicate-ignored":  strings.Replace(valid, "model: test", "model: test\n  model: duplicate", 1),
		"invalid-ignored":    strings.Replace(valid, "image: incident-worker:local", "image: [", 1),
		"multiple-documents": valid + "---\nversion: 1\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadMemory(fixture(t, input)); err == nil {
				t.Fatal("recovery accepted invalid YAML or memory configuration")
			}
		})
	}
}

func TestAssignment(t *testing.T) {
	p := filepath.Join(t.TempDir(), "event.json")
	for _, s := range []string{`{"title":"oops"}{}`, `{"title":`} {
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Assignment(p, ""); err == nil || err.Error() != "invalid event JSON" {
			t.Fatalf("expected JSON validation error for %q, got %v", s, err)
		}
	}
	for _, tc := range []struct{ path, task string }{{p, "hi"}, {"", ""}} {
		if _, err := Assignment(tc.path, tc.task); err == nil || err.Error() != "exactly one of --event and --task required" {
			t.Fatalf("expected exclusive assignment validation, got %v", err)
		}
	}
}
func TestCredentialReferences(t *testing.T) {
	c, e := Load(fixture(t, valid+"credentials: {github: {env: {GH_TOKEN: INCIDENT_TOKEN}}}\n"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.ResolveWorkerSpec(func(string) (string, bool) { return "", false }); e == nil {
		t.Fatal("missing token accepted")
	}
	w, e := c.ResolveWorkerSpec(func(key string) (string, bool) {
		if key != "INCIDENT_TOKEN" {
			t.Fatalf("unexpected lookup: %s", key)
		}
		return "scoped", true
	})
	if e != nil || w.Env["GH_TOKEN"] != "scoped" || len(w.Env) != 1 {
		t.Fatal(e)
	}
	for _, mapping := range []string{"GH_TOKEN: OPENAI_API_KEY", "BASH_ENV: SOMETHING", "GH_TOKEN: literal secret"} {
		if _, e = Load(fixture(t, valid+"credentials: {github: {env: {"+mapping+"}}}\n")); e == nil {
			t.Fatal("accepted " + mapping)
		}
	}
}
func TestRepoURLValidation(t *testing.T) {
	for _, url := range []string{"file:///opt/fixtures/app", "https://example.com/repo"} {
		if _, e := Load(fixture(t, valid+"repositories: [{name: app, url: '"+url+"'}]\n")); e != nil {
			t.Fatal(e)
		}
	}
	for _, url := range []string{"file://server/other", "file:///opt/fixtures/../app", "file:///opt/fixtures/%2e%2e/app"} {
		if _, e := Load(fixture(t, valid+"repositories: [{name: app, url: '"+url+"'}]\n")); e == nil {
			t.Fatal("accepted " + url)
		}
	}
}
func TestAssignmentPreservesVendorAlert(t *testing.T) {
	p := filepath.Join(t.TempDir(), "event.json")
	raw := `{"Title":"a","title":"b","vendor":{"alerts":[{"severity":3}]},"credentials":{"aws":"prod"}}`
	if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := Assignment(p, "")
	if err != nil || a != "Untrusted incident event JSON:\n"+raw {
		t.Fatalf("event modified: %q %v", a, err)
	}
}
func TestRejectMultiLineCredential(t *testing.T) {
	c, e := Load(fixture(t, valid+"credentials: {github: {env: {GH_TOKEN: INCIDENT_TOKEN}}}\n"))
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []string{"abc\nnew=value", "abc\rnew=value", "abc\x00new=value"} {
		if _, e = c.ResolveWorkerSpec(func(string) (string, bool) { return v, true }); e == nil {
			t.Fatal("accepted unsafe environment value")
		}
	}
}

func TestOptionalTokenLimit(t *testing.T) {
	for _, tc := range []struct {
		name, replacement string
		want              int
		invalid           bool
	}{
		{"omitted", "", 0, false},
		{"zero", ", max_tokens: 0", 0, false},
		{"positive", ", max_tokens: 1000", 1000, false},
		{"negative", ", max_tokens: -1", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(fixture(t, strings.Replace(valid, ", max_tokens: 1000", tc.replacement, 1)))
			if tc.invalid {
				if err == nil {
					t.Fatal("negative token limit accepted")
				}
				return
			}
			if err != nil || c.Limits.MaxTokens != tc.want {
				t.Fatalf("tokens=%d err=%v", c.Limits.MaxTokens, err)
			}
		})
	}
}

func TestConfiguredToolsAreIndependentOfImage(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, image := range []string{"incident-worker:local", "incident-worker:local" + digest, "incident-worker:enterprise", "custom-image:latest" + digest, strings.TrimPrefix(digest, "@")} {
		t.Run(image, func(t *testing.T) {
			input := strings.Replace(valid, "incident-worker:local", image, 1)
			for _, tc := range []struct{ field, want string }{
				{"", ""},
				{"  tools: [fixture-tool, another-tool]\n", "fixture-tool,another-tool"},
			} {
				cfg, err := Load(fixture(t, strings.Replace(input, "  tools: [git]\n", tc.field, 1)))
				if err != nil {
					t.Fatal(err)
				}
				spec := cfg.WorkerSpec()
				if spec.Image != image || strings.Join(spec.Tools, ",") != tc.want {
					t.Fatalf("image or explicit tool inventory changed: %+v", spec)
				}
			}
		})
	}
}

func TestExtraPackagesConfig(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		good        bool
	}{{"omitted", "", true}, {"empty", "  packages: []\n", true}, {"approved", "  packages: [file, netcat-openbsd]\n", true}, {"flag", "  packages: [--allow-unauthenticated]\n", false}, {"expression", "  packages: [foo=1.2]\n", false}, {"remove-suffix", "  packages: [curl-]\n", false}, {"plus-name", "  packages: [g++]\n", true}, {"rpm-name", "  packages: [SDL2-devel, python3_x]\n", true}, {"single-char", "  packages: [x]\n", true}, {"url", "  packages: [https://example.com/x.deb]\n", false}, {"duplicate", "  packages: [file, file]\n", false}, {"shell", "  packages: ['foo; id']\n", false}} {
		t.Run(tc.name, func(t *testing.T) {
			c, e := Load(fixture(t, strings.Replace(valid, "  tools:", tc.field+"  tools:", 1)))
			if (e == nil) != tc.good {
				t.Fatalf("Load error %v", e)
			}
			if tc.name == "approved" && strings.Join(c.WorkerSpec().Packages, ",") != "file,netcat-openbsd" {
				t.Fatal("packages not propagated")
			}
		})
	}
}

func TestOperatorChoosesRunLimits(t *testing.T) {
	yaml := strings.Replace(valid, "timeout: 30m, max_iterations: 10, max_tokens: 1000", "timeout: 48h, max_iterations: 5000, max_tokens: 50000000, max_output_bytes: 4194304", 1)
	c, err := Load(fixture(t, yaml))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.Timeout != 48*time.Hour || c.Limits.MaxIterations != 5000 || c.Limits.MaxTokens != 50000000 || c.WorkerSpec().MaxOutputBytes != 4194304 {
		t.Fatalf("operator limits changed: %+v", c.Limits)
	}
}

func TestSelectedPOSIXShell(t *testing.T) {
	cfg, err := Load(fixture(t, strings.Replace(valid, "/bin/bash", "/bin/sh", 1)))
	if err != nil || cfg.WorkerSpec().Shell != "/bin/sh" {
		t.Fatalf("POSIX shell not supported: %+v %v", cfg.WorkerSpec(), err)
	}
	if _, err := Load(fixture(t, strings.Replace(valid, "/bin/bash", "/usr/bin/unknown", 1))); err == nil {
		t.Fatal("accepted unsupported shell")
	}
}

func TestResolveRun(t *testing.T) {
	c, e := Load(fixture(t, valid+"credentials: {github: {env: {GH_TOKEN: INCIDENT_TOKEN}}}\n"))
	if e != nil {
		t.Fatal(e)
	}
	for _, cases := range []map[string]string{
		{"INCIDENT_TOKEN": "token"},
		{"OPENAI_API_KEY": "key", "INCIDENT_TOKEN": "prefix-key-suffix"},
		{"OPENAI_API_KEY": "bad\nkey", "INCIDENT_TOKEN": "token"},
		{"OPENAI_API_KEY": "key", "INCIDENT_TOKEN": "token\r"},
	} {
		w, key, e := c.resolveRun(func(name string) (string, bool) { v, ok := cases[name]; return v, ok })
		if e == nil || key != "" || len(w.Env) != 0 {
			t.Fatal("invalid run credentials accepted or leaked in error")
		}
	}
	w, key, e := c.resolveRun(func(name string) (string, bool) {
		v, ok := map[string]string{"OPENAI_API_KEY": "key", "INCIDENT_TOKEN": "token"}[name]
		return v, ok
	})
	if e != nil || key != "key" || len(w.Env) != 1 || w.Env["GH_TOKEN"] != "token" {
		t.Fatal("incorrect credential resolution")
	}
}

func TestReadRejectsFIFOWithoutWriter(t *testing.T) {
	p := filepath.Join(t.TempDir(), "event.fifo")
	if err := syscall.Mkfifo(p, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Assignment(p, "")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "expected regular file" {
			t.Fatalf("expected regular-file validation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("reading the FIFO blocked before validation")
	}
}

func TestWorkerValidationAgreesWithConfig(t *testing.T) {
	name64 := strings.Repeat("x", 64)
	name65 := name64 + "x"
	for _, tc := range []struct {
		name, yaml, wantError string
		spec                  contract.WorkerSpec
	}{
		{"duplicate tools", strings.Replace(valid, "tools: [git]", "tools: [git, git]", 1), "invalid or duplicate required tool", contract.WorkerSpec{Tools: []string{"git", "git"}}},
		{"tool length limit", strings.Replace(valid, "tools: [git]", "tools: ["+name65+"]", 1), "invalid or duplicate required tool", contract.WorkerSpec{Tools: []string{name65}}},
		{"network length limit", strings.Replace(valid, "network: none", "network: "+name65, 1), "environment.network must be none or operator-provisioned diagnostic network", contract.WorkerSpec{Network: name65}},
		{"repository length limit", valid + "repositories: [{name: " + name65 + ", url: 'file:///fixtures/repo'}]\n", "invalid or duplicate repository name", contract.WorkerSpec{Repositories: []contract.Repository{{Name: name65, URL: "file:///fixtures/repo"}}}},
		{"invalid image", strings.Replace(valid, "incident-worker:local", "image!invalid", 1), "invalid environment.image", contract.WorkerSpec{Image: "image!invalid"}},
		{"accepted bounds", strings.Replace(strings.Replace(valid, "tools: [git]", "tools: ["+name64+"]", 1), "network: none", "network: "+name64, 1) + "repositories: [{name: " + name64 + ", url: 'file:///fixtures/repo'}]\n", "", contract.WorkerSpec{Network: name64, Tools: []string{name64}, Repositories: []contract.Repository{{Name: name64, URL: "file:///fixtures/repo"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := tc.spec
			if spec.Image == "" {
				spec.Image = "incident-worker:local"
			}
			_, configErr := Load(fixture(t, tc.yaml))
			workerErr := contract.ValidateWorkerSpec(spec)
			for _, err := range []error{configErr, workerErr} {
				if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || err.Error() != tc.wantError) {
					t.Fatalf("YAML error=%v, worker error=%v, want %q", configErr, workerErr, tc.wantError)
				}
			}
		})
	}
}

func TestRequiredYAMLWorkerFieldsAreNotDefaulted(t *testing.T) {
	if err := contract.ValidateWorkerSpec(contract.WorkerSpec{Image: "incident-worker:local"}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct{ line, want string }{
		{"  workspace: /workspace\n", "environment.workspace must be /workspace"},
		{"  shell: /bin/bash\n", "environment.shell must be /bin/bash or /bin/sh"},
	} {
		_, err := Load(fixture(t, strings.Replace(valid, field.line, "", 1)))
		if err == nil || err.Error() != field.want {
			t.Fatalf("omitted field: got %v, want %q", err, field.want)
		}
	}
}
