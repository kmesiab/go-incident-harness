package config

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestOperatorChoosesPackageCount(t *testing.T) {
	// These names are literal, distinct fixtures, not a claim about package
	// availability. Availability belongs to the selected native manager.
	var packages []string
	for i := 1; i <= 65; i++ {
		packages = append(packages, "fixture-package-"+strconv.Itoa(i))
	}
	load := func(names []string) (Config, error) {
		return Load(fixture(t, strings.Replace(valid, "  tools:", "  packages: ["+strings.Join(names, ", ")+"]\n  tools:", 1)))
	}
	cfg, err := load(packages)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := cfg.ResolveWorkerSpec(func(string) (string, bool) { return "", false })
	if err != nil || !slices.Equal(spec.Packages, packages) {
		t.Fatalf("operator package list changed: %v %v", spec.Packages, err)
	}
	if err := contract.ValidateWorkerSpec(spec); err != nil {
		t.Fatalf("worker validation disagreed: %v", err)
	}
	for _, invalid := range []string{packages[0], "--invalid-option", "curl-"} {
		names := append(append([]string(nil), packages...), invalid)
		if _, err := load(names); err == nil {
			t.Fatalf("accepted invalid or duplicate package %q in a long list", invalid)
		}
	}
}
