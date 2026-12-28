package worker

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func inspectWorkerImage(ctx context.Context, image string) (string, string, error) {
	const format = `{{if index .Config "Volumes"}}volumes{{else}}{{.Id}} {{json (index .Config "WorkingDir")}}{{end}}`
	info, err := checked(ctx, nil, "image", "inspect", "--format", format, image)
	if info == "volumes" {
		return "", "", errors.New("worker image must not declare persistent volumes")
	}
	id, raw, _ := strings.Cut(info, " ")
	var dir string
	if err != nil || !imageID.MatchString(id) || json.Unmarshal([]byte(raw), &dir) != nil {
		return "", "", errors.New("cannot resolve approved worker image ID")
	}
	return id, dir, nil
}

func prepareImage(ctx context.Context, s *contract.WorkerSpec, uid string) (string, error) {
	base, dir, err := inspectWorkerImage(ctx, s.Image)
	if err != nil {
		return "", err
	}
	s.Workspace = cmp.Or(s.Workspace, dir, contract.WorkerWorkspace)
	if !contract.ValidWorkspace(s.Workspace) {
		return "", errors.New("invalid worker image working directory")
	}
	s.Image = base
	git := false
	if len(s.Repositories) > 0 {
		git, err = needsGit(ctx, base, uid, s.RunID)
	}
	if err != nil || !git && len(s.Packages) == 0 {
		return "; image " + base, err
	}
	names := slices.Clone(s.Packages)
	if git {
		names = append(names, "git", "ca-certificates")
	}
	slices.Sort(names)
	names = slices.Compact(names)
	s.Image, err = preparePackages(ctx, base, names)
	return "; derived image " + s.Image + " from " + base + "; packages: " + strings.Join(names, ", "), err
}

func preparePackages(ctx context.Context, base string, names []string) (string, error) {
	alias := "incident-harness-approved-base:" + strings.TrimPrefix(base, "sha256:")
	if _, err := checked(ctx, nil, "image", "tag", base, alias); err != nil {
		return "", err
	}
	recipe := fmt.Sprintf("FROM %s\nUSER root\nSHELL [\"/bin/sh\", \"-c\"]\n", alias)
	recipe += "RUN set -eu; set -- '" + strings.Join(names, "' '") + "'; " + nativeInstall + "\n"
	recipe += "USER 10001:10001\n"
	args := []string{"build", "--quiet", "--pull=false", "--network=default"}
	// Docker client proxy config otherwise supplies build args implicitly.
	for _, key := range proxyKeys {
		args = append(args, "--build-arg", key+"=")
	}

	id, err := checked(ctx, strings.NewReader(recipe), append(args, "-")...)
	if err != nil {
		return "", fmt.Errorf("worker package build failed: %w", err)
	}
	if !imageID.MatchString(id) {
		return "", errors.New("missing derived image ID")
	}
	if check, _, err := inspectWorkerImage(ctx, id); err != nil || check != id {
		return "", errors.New("derived worker image unavailable or declares persistent volumes")
	}
	return id, nil
}

// APT must not use insecure repository overrides or unauthenticated acquisition.
const aptGuard = `if grep -qERi '(trusted|allow-insecure|allow-weak|allow-downgrade-to-insecure)[[:space:]]*[:=][[:space:]]*(yes|true|1)([][:space:]]|$)' /etc/apt/sources.list /etc/apt/sources.list.d 2>/dev/null; then echo "insecure APT source override rejected" >&2; exit 1; fi; `
const aptOptions = `-o Acquire::AllowInsecureRepositories=false -o Acquire::AllowDowngradeToInsecureRepositories=false -o APT::Get::AllowUnauthenticated=false`
const aptUpdate = `apt-get ` + aptOptions + ` update --error-on=any; `
const aptInstall = `DEBIAN_FRONTEND=noninteractive apt-get ` + aptOptions + ` install -y --no-install-recommends --no-allow-unauthenticated `

// APT supports + and - action suffixes. Require exact package metadata before
// installation and verify every exact package is installed afterwards.
const aptExact = `for pkg do apt-cache show "$pkg" | grep -Fx "Package: $pkg" >/dev/null || { echo "requested exact package unavailable: $pkg" >&2; exit 1; }; done; ` +
	aptInstall + `"$@"; for pkg do dpkg-query -W -f='${Status}' "$pkg" | grep -Fx "install ok installed" >/dev/null; done; rm -rf /var/lib/apt/lists/*`

const nativeInstall = `if command -v apt-get >/dev/null 2>&1; then ` + aptGuard + aptUpdate + aptExact +
	`; elif command -v apk >/dev/null 2>&1; then apk add --no-cache "$@";` +
	` elif command -v dnf >/dev/null 2>&1; then dnf -y install "$@"; dnf clean all;` +
	` elif command -v microdnf >/dev/null 2>&1; then microdnf -y install "$@"; microdnf clean all;` +
	` elif command -v yum >/dev/null 2>&1; then yum -y install "$@"; yum clean all;` +
	` elif command -v zypper >/dev/null 2>&1; then zypper --non-interactive install --no-recommends "$@"; zypper clean -a;` +
	` elif command -v pacman >/dev/null 2>&1; then pacman -Syu --noconfirm --needed "$@";` +
	` else echo "unsupported native package manager; select a trusted image containing the requested packages" >&2; exit 1; fi`

// The probe has no worker credentials, repository or network.
func needsGit(ctx context.Context, image, uid, runID string) (bool, error) {
	probe := &container{name: "incident-probe-" + rand.Text()}
	probe.spec.RunID = runID
	args := append(probe.runArgs("--rm", uid), "--network", "none", "--read-only", "--cap-drop=ALL",
		"--workdir=/", "--entrypoint=/bin/sh", image, "-c", "git --version >/dev/null 2>&1 || exit 1")
	res, err := docker(ctx, nil, contract.DefaultOutputBytes, args...)
	if err != nil || res.ExitCode != 0 && res.ExitCode != 1 {
		return false, errors.Join(err, errors.New("cannot check worker Git availability"), probe.Close())
	}
	return res.ExitCode == 1, nil
}
