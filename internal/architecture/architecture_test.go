package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/config"
)

const module = "github.com/kmesiab/go-incident-harness/"

// TestDependencyDirection enforces direct production dependencies; test code
// may import adapters to exercise integration boundaries.
func TestDependencyDirection(t *testing.T) {
	allowed := map[string][]string{
		"cmd/incident":         {"internal/application", "internal/config", "internal/engine"},
		"internal/application": {"internal/config", "internal/contract", "internal/engine", "internal/memory", "internal/model", "internal/worker"},
		"internal/config":      {"internal/contract"},
		"internal/contract":    {},
		"internal/engine":      {"internal/contract"},
		"internal/memory":      {"internal/config", "internal/contract", "internal/store"},
		"internal/model":       {"internal/contract"},
		"internal/store":       {"internal/contract"},
		"internal/worker":      {"internal/contract"},
	}
	infrastructure := map[string]string{
		"database/sql":       "internal/store",
		"modernc.org/sqlite": "internal/store",
		"net/http":           "internal/model",
		"os/exec":            "internal/worker",
	}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, filepath.Dir(file))
			if err != nil {
				return err
			}
			owner := filepath.ToSlash(rel)
			deps, ok := allowed[owner]
			if !ok {
				t.Errorf("%s: undocumented production component %s; update the design contract first", file, owner)
				return nil
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				return err
			}
			for _, imp := range parsed.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if required, exists := infrastructure[path]; exists && required != owner {
					t.Errorf("%s: %s must be owned by %s, not %s", file, path, required, owner)
				}
				if !strings.HasPrefix(path, module) {
					continue
				}
				target := strings.TrimPrefix(path, module)
				found := false
				for _, dep := range deps {
					if dep == target {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("%s: forbidden dependency %s -> %s", file, owner, target)
				}
				if owner == "cmd/incident" && target == "internal/engine" {
					// The CLI may use the existing terminal approval adapter
					// but not invoke the investigation engine.
					alias := "engine"
					if imp.Name != nil {
						alias = imp.Name.Name
					}
					if alias == "." || alias == "_" {
						t.Errorf("%s: invalid CLI engine import alias %q", file, alias)
						continue
					}
					ast.Inspect(parsed, func(n ast.Node) bool {
						if s, ok := n.(*ast.SelectorExpr); ok {
							if id, ok := s.X.(*ast.Ident); ok && id.Name == alias && s.Sel.Name != "CommandApproval" {
								t.Errorf("%s: CLI may only use engine.CommandApproval, not %s", file, s.Sel.Name)
							}
						}
						return true
					})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestShippedConfigurationsUseRuntimePrompt loads the actual committed
// configurations through the production YAML loader, not a mock.
func TestShippedConfigurationsUseRuntimePrompt(t *testing.T) {
	root := filepath.Join("..", "..")
	runtimePrompt, err := os.ReadFile(filepath.Join(root, "prompts", "incident.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{
		"harness.example.yaml", "benchmarks/weird-earth/glm.yaml", "benchmarks/weird-earth/muse.yaml",
	} {
		cfg, err := config.Load(filepath.Join(root, file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if cfg.InstructionText != string(runtimePrompt) {
			t.Errorf("%s: must load the actual incident runtime prompt, not contributor instructions", file)
		}
	}
}

func TestLegacyConfigCannotSendContributorInstructions(t *testing.T) {
	root := filepath.Join("..", "..")
	example, err := os.ReadFile(filepath.Join(root, "harness.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	contributor, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	legacy := strings.ReplaceAll(string(example), "./prompts/incident.md", "./AGENTS.md")
	cfgPath := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(cfgPath, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(promptPath, contributor, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(cfgPath); err == nil || !strings.Contains(err.Error(), "points to contributor instructions") {
		t.Fatalf("expected contributor prompt rejection, got %v", err)
	}
	// A user's own prompt may legitimately retain the former filename.
	custom := "Investigate the incident using ordinary Linux tools.\n"
	if err := os.WriteFile(promptPath, []byte(custom), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || cfg.InstructionText != custom {
		t.Fatalf("custom runtime prompt changed: %q, %v", cfg.InstructionText, err)
	}
}
