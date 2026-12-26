package application

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestScratchMetadataPersistsEffectiveConfiguration(t *testing.T) {
	// Stop at the first Docker call. The application's normal started-event
	// path uses the real SQLite store, without a container or model request.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APPLICATION_TEST_KEY", "synthetic-test-key")
	ctx := context.Background()

	for _, tc := range []struct {
		name, settings string
		directOmission bool
		workspace, tmp int64
	}{
		{"yaml defaults", "", false, 512, 128},
		{"direct omitted settings", "", true, 512, 128},
		{"configured", ", workspace_scratch_mib: 1024, tmp_scratch_mib: 256", false, 1024, 256},
		{"root", ", user: root", false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfigWithEnvironment(t, tc.settings)
			if tc.directOmission {
				cfg.Environment.WorkspaceScratchMiB, cfg.Environment.TmpScratchMiB = nil, nil
			}
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			result, err := svc.Run(ctx, RunRequest{Task: "test assignment"})
			if err == nil || result.RunID == "" || result.Status != contract.StatusIncomplete {
				t.Fatalf("expected a started run with failed Docker provisioning: %+v %v", result, err)
			}
			events, err := Replay(ctx, cfg.Memory, result.RunID)
			if err != nil || len(events) == 0 || events[0].Kind != contract.EventStarted || events[0].Metadata == nil {
				t.Fatalf("missing started metadata: %+v %v", events, err)
			}
			meta := events[0].Metadata
			if meta.WorkspaceScratchMiB != tc.workspace || meta.TmpScratchMiB != tc.tmp {
				t.Fatalf("wrong replayed scratch quotas: %+v; want workspace=%d tmp=%d", meta, tc.workspace, tc.tmp)
			}
			if tc.workspace == 0 {
				serialized, err := json.Marshal(meta)
				if err != nil || strings.Contains(string(serialized), "scratch_mib") {
					t.Fatalf("root scratch settings were not omitted: %s %v", serialized, err)
				}
			}
		})
	}
}

// A caller may construct a Config in Go without Load's defaulting pass.
// The same contract-normalized settings must reach the engine, worker and
// persisted launch record.
func TestDirectConfigUsesNormalizedWorkerSpec(t *testing.T) {
	cfg := testConfig(t)
	cfg.Environment = config.Environment{Image: cfg.Environment.Image}
	cfg.Limits.MaxOutputBytes = 0

	dir := t.TempDir()
	log := filepath.Join(dir, "run-args")
	script := `#!/bin/sh
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
 run) for arg do
  if [ "$arg" = "--detach" ]; then
   printf '%s\n' "$@" > "$DOCKER_TEST_LOG"
   printf 'controlled worker startup failure\n' >&2
   exit 42
  fi
 done;;
 rm) ;;
 *) exit 99;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("APPLICATION_TEST_KEY", "synthetic-test-key")
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := svc.Run(ctx, RunRequest{Task: "test assignment"})
	if err == nil || !strings.Contains(err.Error(), "controlled worker startup failure") ||
		result.RunID == "" || result.Status != contract.StatusIncomplete {
		t.Fatalf("expected to reach actual Docker provisioning boundary: %+v %v", result, err)
	}
	args, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--workdir\n/workspace\n",
		"--entrypoint=/bin/bash\n",
		"--user\n10001:10001\n",
		"--network\nnone\n",
		"--read-only\n",
		"--cap-drop=ALL\n",
		"--tmpfs\n/workspace:rw,nosuid,nodev,exec,size=512m,uid=10001,gid=10001,mode=0700\n",
		"--tmpfs\n/tmp:rw,nosuid,nodev,exec,size=128m,mode=1777\n",
	} {
		if !strings.Contains("\n"+string(args), "\n"+want) {
			t.Fatalf("normalized Docker args missing %q: %q", want, args)
		}
	}
	events, err := Replay(ctx, cfg.Memory, result.RunID)
	if err != nil || len(events) == 0 || events[0].Kind != contract.EventStarted || events[0].Metadata == nil {
		t.Fatalf("missing started metadata: %+v %v", events, err)
	}
	meta := events[0].Metadata
	if meta.MaxOutputBytes != contract.DefaultOutputBytes ||
		meta.WorkspaceScratchMiB != contract.DefaultWorkspaceScratchMiB ||
		meta.TmpScratchMiB != contract.DefaultTmpScratchMiB {
		t.Fatalf("wrong normalized launch metadata: %+v", meta)
	}
}
