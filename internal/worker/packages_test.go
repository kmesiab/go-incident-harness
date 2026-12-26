package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestExtraPackageBuild(t *testing.T) {
	var many []string
	for i := 1; i <= 65; i++ {
		many = append(many, "fixture-package-"+strconv.Itoa(i))
	}
	for _, tc := range []struct {
		name                 string
		packages             []string
		buildExit, probeExit string
		wantBuild, wantError bool
		derivedVolumes       string
	}{
		{"present", nil, "0", "0", false, false, "null"},
		{"missing", nil, "0", "1", true, false, "null"},
		{"missing-build-failed", nil, "1", "1", true, true, "null"},
		{"unusable-image", nil, "0", "125", false, true, "null"},
		{"enabled", []string{"netcat-openbsd", "file", "g++"}, "0", "0", true, false, "null"},
		{"missing+extra", []string{"netcat-openbsd", "file"}, "0", "1", true, false, "null"},
		{"failed", []string{"file"}, "1", "0", true, true, "null"},
		{"invalid", []string{"curl-"}, "0", "0", false, true, "null"},
		{"derived-volume", []string{"file"}, "0", "0", true, true, `{"/persistent":{}}`},
		{"operator count", many, "0", "0", true, false, "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			recipe := filepath.Join(dir, "recipe")
			baseID := "sha256:" + strings.Repeat("a", 64)
			derivedID := "sha256:" + strings.Repeat("b", 64)
			script := `#!/bin/sh
printf '%s\n' "$*" >> "$TEST_LOG"
case "$1" in
 image) case "$*" in
    *'{{.Id}}'*) case "$*" in *"$TEST_DERIVED") printf '%s\n' "$TEST_DERIVED";; *) printf '%s\n' "$TEST_BASE";; esac ;;
    *'{{json .Config.Volumes}}'*) case "$*" in *"$TEST_DERIVED") printf '%s' "$TEST_DERIVED_VOLUMES";; *) printf 'null';; esac;;
  esac;;
 run) case "$*" in *--detach*) exit 0;; *--entrypoint=/bin/sh*) exit "$TEST_PROBE_EXIT";; esac;;
 build) cat > "$TEST_RECIPE"; test "$TEST_BUILD_EXIT" = 0 || exit 1; printf '%s\n' "$TEST_DERIVED";;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("TEST_LOG", log)
			t.Setenv("TEST_RECIPE", recipe)
			t.Setenv("TEST_BASE", baseID)
			t.Setenv("TEST_DERIVED", derivedID)
			t.Setenv("TEST_DERIVED_VOLUMES", tc.derivedVolumes)
			t.Setenv("TEST_BUILD_EXIT", tc.buildExit)
			t.Setenv("TEST_PROBE_EXIT", tc.probeExit)
			w, e := New().Provision(context.Background(), contract.WorkerSpec{Image: "approved:local", Packages: tc.packages, Env: map[string]string{"GH_TOKEN": "not-for-build"}})
			if (e != nil) != tc.wantError {
				t.Fatalf("unexpected result: %v", e)
			}
			if w != nil {
				inv, e := w.Inventory(context.Background())
				if e != nil {
					t.Fatal(e)
				}
				provenance := "; image " + baseID
				if tc.wantBuild {
					provenance = "; derived image " + derivedID + " from " + baseID
				}
				if !strings.Contains(inv.Environment, provenance) {
					t.Fatalf("missing image provenance %q: %+v", provenance, inv)
				}
				if tc.probeExit == "1" && !strings.Contains(inv.Environment, "mandatory Git baseline") {
					t.Fatal("missing Git baseline provenance")
				}
				if e = w.Close(); e != nil {
					t.Fatal(e)
				}
			}
			logs, logErr := os.ReadFile(log)
			if logErr != nil && tc.name != "invalid" {
				t.Fatal(logErr)
			}
			calls := string(logs)
			countCall := func(want string) int {
				count := 0
				for _, call := range strings.Split(calls, "\n") {
					if call == want {
						count++
					}
				}
				return count
			}
			if tc.name != "invalid" {
				// Resolve the approved tag once, check volumes by immutable ID,
				// and don't resolve the base a second time before package build.
				if countCall("image inspect --format {{.Id}} approved:local") != 1 ||
					countCall("image inspect --format {{.Id}} "+baseID) != 0 ||
					countCall("image inspect --format {{json .Config.Volumes}} "+baseID) != 1 {
					t.Fatalf("duplicate base inspection or missing immutable volume check: %s", calls)
				}
			}
			if tc.wantBuild && tc.buildExit == "0" {
				if countCall("image inspect --format {{.Id}} "+derivedID) != 1 ||
					countCall("image inspect --format {{json .Config.Volumes}} "+derivedID) != 1 {
					t.Fatalf("derived image was not checked exactly once: %s", calls)
				}
			}
			if tc.derivedVolumes != "null" && (e == nil || !strings.Contains(e.Error(), "declares persistent volumes")) {
				t.Fatalf("derived image volume accepted: %v", e)
			}
			if strings.Contains(calls, "build --") != tc.wantBuild {
				t.Fatalf("build behavior: %s", calls)
			}
			if tc.wantError && strings.Contains(calls, "--detach") {
				t.Fatal("failed build started a worker")
			}
			if !tc.wantBuild || tc.wantError {
				return
			}
			contents, e := os.ReadFile(recipe)
			if e != nil {
				t.Fatal(e)
			}
			s := string(contents)
			// Package manager dispatch is executed independently below. This
			// test covers the Docker build handoff and selected package set.
			parts := []string{"FROM incident-harness-approved-base:" + strings.Repeat("a", 64), "USER root", "USER 10001:10001"}
			for _, pkg := range tc.packages {
				parts = append(parts, "'"+pkg+"'")
			}
			if tc.probeExit == "1" {
				parts = append(parts, "'git'", "'ca-certificates'", "git --version")
			}
			for _, part := range parts {
				if !strings.Contains(s, part) {
					t.Fatalf("missing recipe %q", part)
				}
			}
			if strings.Contains(s, "not-for-build") || strings.Contains(s, "COPY ") || strings.Contains(s, "ADD ") {
				t.Fatal("build includes credential or build context")
			}
			for _, part := range []string{"build --quiet --pull=false --network=default", "--build-arg HTTP_PROXY=", "--build-arg ftp_proxy= -", "--entrypoint=/bin/bash", "--network none", derivedID + " -c exec sleep 86400000"} {
				if !strings.Contains(calls, part) {
					t.Fatalf("missing invocation %q in %s", part, calls)
				}
			}
			if strings.Contains(calls, "not-for-build") || strings.Contains(calls, "--secret") || strings.Contains(calls, "--mount") || strings.Contains(calls, "--privileged") {
				t.Fatal("unsafe Docker invocation")
			}
		})
	}
}

// A successful base probe is not enough: verify Git under the actual runtime
// identity before checking out any configured repositories or exposing a worker.
func TestGitUnavailableAtRuntimeStopsBeforeCheckout(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TEST_LOG"
case "$1" in
 image) case $4 in '{{.Id}}') printf 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;; '{{json .Config.Volumes}}') printf 'null' ;; *) exit 99 ;; esac ;;
 exec) case "$*" in *"git --version"*) exit 1 ;; esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("TEST_LOG", log)
	w, err := New().Provision(context.Background(), contract.WorkerSpec{
		Image: "approved:local", Repositories: []contract.Repository{{Name: "app", URL: "https://example.com/app"}},
	})
	if err == nil || w != nil || !strings.Contains(err.Error(), "mandatory Git baseline unavailable") {
		t.Fatalf("missing Git was permitted: %v %v", w, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "clone") || !strings.Contains(string(data), "rm --force --volumes") {
		t.Fatalf("checkout ran or failed worker was not removed: %s", data)
	}
}

// Exercise the generated shell dispatch with isolated fake executables, not the
// host package manager. Only the image-native manager should see package args.
func TestNativePackageInstallDispatch(t *testing.T) {
	for _, tc := range []struct {
		manager, install string
	}{
		{"apk", "add --no-cache"},
		{"dnf", "-y install"},
		{"microdnf", "-y install"},
		{"yum", "-y install"},
		{"zypper", "--non-interactive install --no-recommends"},
		{"pacman", "-Syu --noconfirm --needed"},
		{"apt-get", "install -y --no-install-recommends --no-allow-unauthenticated"},
		{"", ""},
	} {
		t.Run(tc.manager, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.manager != "" {
				write(tc.manager, "printf '%s\\n' \"$*\" >> \"$TEST_LOG\"")
			}
			if tc.manager == "apt-get" {
				write("apt-cache", `printf 'Package: %s
' "$2"`)
				write("dpkg-query", `printf '%s
' "install ok installed"`)
				write("grep", `if [ "$1" = "-qERi" ]; then exit 1; fi; exec /bin/grep "$@"`)
				write("rm", "exit 0")
			}
			write("git", "printf '%s\\n' \"git $*\" >> \"$TEST_LOG\"")
			cmd := exec.Command("/bin/sh", "-c", packageInstall([]string{"ca-certificates", "g++", "git"}, true))
			cmd.Env = []string{"PATH=" + dir, "TEST_LOG=" + log}
			output, err := cmd.CombinedOutput()
			if tc.manager == "" {
				if err == nil || !strings.Contains(string(output), "unsupported native package manager") {
					t.Fatalf("unsupported manager: %v, %s", err, output)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tc.install+" ca-certificates g++ git") || !strings.Contains(string(data), "git --version") {
				t.Fatalf("wrong native invocation: %s", data)
			}
		})
	}
}

// APT action suffix syntax is not a substitute for a literal package record.
func TestAPTRejectsNonexistentLiteralBeforeInstall(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	for name, body := range map[string]string{
		"apt-get": `printf '%s
' "$*" >> "$TEST_LOG"`,
		"apt-cache": `printf '%s
' "Package: curl"`,
		"grep": `if [ "$1" = "-qERi" ]; then exit 1; fi; exec /bin/grep "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", packageInstall([]string{"curl+"}, false))
	cmd.Env = []string{"PATH=" + dir, "TEST_LOG=" + log}
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "requested exact package unavailable: curl+") {
		t.Fatalf("action suffix allowed: %v, %s", err, output)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "install") {
		t.Fatalf("attempted install for nonexistent literal: %s", data)
	}
}

// The operator needs the complete failure message, not an opaque build error.
// If either stream was truncated, withhold stderr: it may end mid-credential.
func TestPackageBuildFailureDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name       string
		installGit bool
		overflow   string
		want       string
	}{
		{"extra", false, "", "configured extra packages build failed: requested exact package unavailable: missing-package"},
		{"git", true, "", "mandatory Git baseline provisioning failed: requested exact package unavailable: missing-package"},
		{"truncated-stderr", false, "stderr", "configured extra packages build failed: build output truncated; diagnostics withheld"},
		{"truncated-stdout", true, "stdout", "mandatory Git baseline provisioning failed: build output truncated; diagnostics withheld"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := `#!/bin/sh
case "$1" in
 image) case "$2" in
  tag) exit 0;;
  *) exit 99;;
 esac;;
 build)
  cat >/dev/null
  printf '%s\n' 'requested exact package unavailable: missing-package' >&2
  case "$TEST_OVERFLOW" in
   stderr) head -c "$TEST_OVERFLOW_BYTES" /dev/zero | tr '\000' x >&2;;
   stdout) head -c "$TEST_OVERFLOW_BYTES" /dev/zero | tr '\000' x;;
  esac
  exit 1;;
 *) exit 99;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("TEST_OVERFLOW", tc.overflow)
			t.Setenv("TEST_OVERFLOW_BYTES", strconv.Itoa(contract.DefaultOutputBytes+1))
			_, err := preparePackages(context.Background(), "sha256:"+strings.Repeat("a", 64), []string{"missing-package"}, tc.installGit)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}
