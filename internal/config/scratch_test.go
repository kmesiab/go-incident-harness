package config

import (
	"strconv"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestScratchConfiguration(t *testing.T) {
	max := strconv.FormatInt(contract.MaxScratchMiB, 10)
	tooLarge := strconv.FormatInt(contract.MaxScratchMiB+1, 10)
	for _, tc := range []struct {
		name, setting  string
		workspace, tmp int64
		wantError      string
	}{
		{"defaults", "", 512, 128, ""},
		{"workspace only", "  workspace_scratch_mib: 1024\n", 1024, 128, ""},
		{"both", "  workspace_scratch_mib: 2048\n  tmp_scratch_mib: 256\n", 2048, 256, ""},
		{"minimum", "  workspace_scratch_mib: 1\n  tmp_scratch_mib: 1\n", 1, 1, ""},
		{"representable maximum", "  workspace_scratch_mib: " + max + "\n", contract.MaxScratchMiB, 128, ""},
		{"workspace overflow", "  workspace_scratch_mib: " + tooLarge + "\n", 0, 0, "workspace_scratch_mib"},
		{"tmp overflow", "  tmp_scratch_mib: " + tooLarge + "\n", 0, 0, "tmp_scratch_mib"},
		{"workspace zero", "  workspace_scratch_mib: 0\n", 0, 0, "workspace_scratch_mib"},
		{"tmp zero", "  tmp_scratch_mib: 0\n", 0, 0, "tmp_scratch_mib"},
		{"negative", "  tmp_scratch_mib: -1\n", 0, 0, "tmp_scratch_mib"},
		{"fractional", "  tmp_scratch_mib: 1.5\n", 0, 0, "invalid YAML"},
		{"string", "  workspace_scratch_mib: unlimited\n", 0, 0, "invalid YAML"},
		{"integer overflow", "  workspace_scratch_mib: 9223372036854775808\n", 0, 0, "invalid YAML"},
		{"root", "  user: root\n", 0, 0, ""},
		{"root workspace quota", "  user: root\n  workspace_scratch_mib: 1\n", 0, 0, "only for environment.user: incident"},
		{"root tmp quota", "  user: root\n  tmp_scratch_mib: 1\n", 0, 0, "only for environment.user: incident"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(fixture(t, strings.Replace(valid, "  tools:", tc.setting+"  tools:", 1)))
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected error %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// Resolve the actual worker spec supplied to the run; no credentials.
			spec, err := c.ResolveWorkerSpec(func(string) (string, bool) { return "", false })
			if err != nil || spec.WorkspaceScratchMiB != tc.workspace || spec.TmpScratchMiB != tc.tmp {
				t.Fatalf("workspace=%d tmp=%d err=%v; want %d %d", spec.WorkspaceScratchMiB, spec.TmpScratchMiB, err, tc.workspace, tc.tmp)
			}
		})
	}
}
