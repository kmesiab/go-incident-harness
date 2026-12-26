package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestScratchQuotasInActualDockerInvocation(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\0' "$#" "$@" >> "$DOCKER_TEST_LOG"
case "$1" in
 image) case "$4" in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';; '{{json .Config.Volumes}}') printf 'null';; *) exit 99;; esac;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, user             string
		workspace, tmp         int64
		wantWorkspace, wantTmp string
	}{
		{"default", "", 0, 0, "512m", "128m"},
		{"configured", contract.WorkerUserIncident, 3072, 512, "3072m", "512m"},
		{"root", contract.WorkerUserRoot, 0, 0, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(dir, tc.name)
			t.Setenv("DOCKER_TEST_LOG", log)
			w, err := New().Provision(context.Background(), contract.WorkerSpec{
				Image: "incident-worker:local", User: tc.user, WorkspaceScratchMiB: tc.workspace, TmpScratchMiB: tc.tmp,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			run := findCall(t, recordedArgs(t, log), func(a []string) bool { return a[0] == "run" && slices.Contains(a, "--detach") })
			if tc.user == contract.WorkerUserRoot {
				if slices.Contains(run, "--tmpfs") || slices.Contains(run, "--read-only") {
					t.Fatalf("root received nonroot scratch settings: %q", run)
				}
				return
			}
			if !hasArgs(run, "--tmpfs", "/workspace:rw,nosuid,nodev,exec,size="+tc.wantWorkspace+",uid=10001,gid=10001,mode=0700") ||
				!hasArgs(run, "--tmpfs", "/tmp:rw,nosuid,nodev,exec,size="+tc.wantTmp+",mode=1777") ||
				!slices.Contains(run, "--read-only") || !slices.Contains(run, "--cap-drop=ALL") {
				t.Fatalf("nonroot scratch quota or isolation mismatch: %q", run)
			}
		})
	}
}
