//go:build docker_integration

package integration

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

// Exercise Docker's real context matcher, not a reimplementation of its glob rules.
func TestDockerContextIncludesOnlyRequiredFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	ignore, err := os.ReadFile("../../.dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".dockerignore"), ignore, 0600); err != nil {
		t.Fatal(err)
	}
	included := []string{
		"worker/playwright/package.json",
		"worker/playwright/package-lock.json",
	}
	excluded := []string{
		"harness.yaml",
		"worker/local-data.txt",
		"worker/playwright/local-data.txt",
		"worker/playwright/node_modules/cache.txt",
		"worker/playwright/browsers/cache.txt",
	}
	for _, file := range append(append([]string{}, included...), excluded...) {
		p := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("harmless test file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY . /context/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	tag := "incident-context-test:" + hex.EncodeToString(id[:])
	docker(t, ctx, "build", "--network", "none", "--quiet", "-t", tag, dir)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(t, clean, "image", "rm", tag)
	})
	container := docker(t, ctx, "create", tag, "/unused")
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(t, clean, "rm", container)
	})
	output, err := exec.CommandContext(ctx, "docker", "export", container).Output()
	if err != nil {
		t.Fatal(err)
	}
	actual := make(map[string]bool)
	tr := tar.NewReader(bytes.NewReader(output))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			actual[strings.TrimPrefix(strings.TrimPrefix(h.Name, "/"), "./")] = true
		}
	}
	for _, name := range included {
		if !actual["context/"+name] {
			t.Fatalf("required context file absent: %s", name)
		}
	}
	for _, name := range excluded {
		if actual["context/"+name] {
			t.Fatalf("unexpected file in build context: %s", name)
		}
	}
}

func TestNonrootWorkerCanExecuteTemporaryScript(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	image := os.Getenv("BASE_IMAGE")
	if image == "" {
		image = "incident-worker:local"
	}
	w, err := worker.New().Provision(ctx, contract.WorkerSpec{
		Image: image, User: contract.WorkerUserIncident,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	result := run(t, ctx, w, `set -eu
test "$(id -u)" = 10001
p=$(mktemp /tmp/incident-script.XXXXXX)
trap 'rm -f "$p"' EXIT
printf '#!/bin/sh\nprintf scratch-execution-ok\n' > "$p"
chmod 700 "$p"
"$p"`)
	if result.Stdout != "scratch-execution-ok" {
		t.Fatalf("temporary script output: %q", result.Stdout)
	}
}

// A root worker can have data in its image's workspace. Verify that a configured
// checkout cannot overwrite or remove that data, and that sleep may live on PATH
// rather than at /bin/sleep.
func TestRootWorkerPreservesExistingCheckoutDestination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	image := os.Getenv("BASE_IMAGE")
	if image == "" {
		image = "incident-worker:local"
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	tag := "incident-workspace-test:" + hex.EncodeToString(id[:])
	dir := t.TempDir()
	recipe := "FROM " + image + "\nUSER root\n" +
		"RUN mkdir -p /workspace/existing /opt/worker-bin && printf preserved > /workspace/existing/marker && mv \"$(command -v sleep)\" /opt/worker-bin/sleep && test ! -e /bin/sleep\n" +
		"ENV PATH=/opt/worker-bin:$PATH\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(recipe), 0600); err != nil {
		t.Fatal(err)
	}
	docker(t, ctx, "build", "--network", "none", "--pull=false", "--quiet", "-t", tag, dir)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(t, clean, "image", "rm", tag)
	})
	w, err := worker.New().Provision(ctx, contract.WorkerSpec{
		Image: tag, User: contract.WorkerUserRoot, Shell: "/bin/sh",
		Repositories: []contract.Repository{
			{Name: "existing", URL: "file:///nonexistent"},
			{Name: "new", URL: "file:///nonexistent"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	inv, err := w.Inventory(ctx)
	access := strings.Join(inv.Access, ";")
	if err != nil || len(inv.Revisions) != 0 || !strings.Contains(access, "repository existing: checkout destination unavailable") ||
		!strings.Contains(access, "repository new: clone failed") {
		t.Fatalf("unexpected inventory: %+v %v", inv, err)
	}
	result := run(t, ctx, w, `set -eu
test "$(command -v sleep)" = /opt/worker-bin/sleep
test ! -e /bin/sleep
test ! -e /workspace/new
cat /workspace/existing/marker`)
	if result.Stdout != "preserved" {
		t.Fatalf("existing workspace file changed: %q", result.Stdout)
	}
}
