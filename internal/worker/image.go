package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func inspectWorkerImage(ctx context.Context, image string) (string, error) {
	id, err := checked(ctx, nil, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || !imageID.MatchString(id) {
		return "", errors.New("cannot resolve approved worker image ID")
	}
	volumes, err := checked(ctx, nil, "image", "inspect", "--format", "{{json .Config.Volumes}}", id)
	if err != nil || volumes != "null" && volumes != "{}" {
		return "", errors.New("worker image must not declare persistent volumes")
	}
	return id, nil
}
func prepareImage(ctx context.Context, image string, packages []string, uid, runID string) (string, string, error) {
	base, err := inspectWorkerImage(ctx, image)
	if err != nil {
		return "", "", err
	}
	git, err := needsGit(ctx, base, uid, runID)
	if err != nil || !git && len(packages) == 0 {
		return base, "; image " + base, err
	}
	id, err := preparePackages(ctx, base, packages, git)
	if err != nil {
		return "", "", err
	}
	if check, err := inspectWorkerImage(ctx, id); err != nil || check != id {
		return "", "", errors.New("derived worker image unavailable or declares persistent volumes")
	}
	provenance := "; derived image " + id + " from " + base
	if git {
		provenance += " with mandatory Git baseline"
	}
	if len(packages) > 0 {
		provenance += "; operator-approved packages: " + strings.Join(packages, ", ")
	}
	return id, provenance, nil
}
func preparePackages(ctx context.Context, base string, packages []string, git bool) (string, error) {
	alias := "incident-harness-approved-base:" + strings.TrimPrefix(base, "sha256:")
	if _, err := checked(ctx, nil, "image", "tag", base, alias); err != nil {
		return "", err
	}
	names := slices.Clone(packages)
	failure := "configured extra packages build failed"
	if git {
		names = append(names, "git", "ca-certificates")
		failure = "mandatory Git baseline provisioning failed"
	}
	slices.Sort(names)
	recipe := fmt.Sprintf("FROM %s\nUSER root\nSHELL [\"/bin/sh\", \"-c\"]\n", alias)
	recipe += "RUN " + packageInstall(slices.Compact(names), git) + "\n"
	recipe += "USER 10001:10001\n"
	args := []string{"build", "--quiet", "--pull=false", "--network=default"}
	// Docker client proxy config otherwise supplies build args implicitly.
	for _, key := range proxyKeys {
		args = append(args, "--build-arg", key+"=")
	}

	id, err := checked(ctx, strings.NewReader(recipe), append(args, "-")...)
	if err != nil {
		return "", fmt.Errorf("%s: %w", failure, err)
	}
	if !imageID.MatchString(id) {
		return "", errors.New("missing derived image ID")
	}
	return id, nil
}

// APT must not use insecure repository overrides or unauthenticated acquisition.
const aptGuard = `if grep -qERi '(trusted|allow-insecure|allow-weak|allow-downgrade-to-insecure)[[:space:]]*[:=][[:space:]]*(yes|true|1)([][:space:]]|$)' /etc/apt/sources.list /etc/apt/sources.list.d 2>/dev/null; then echo "insecure APT source override rejected" >&2; exit 1; fi; `
const aptOptions = `-o Acquire::AllowInsecureRepositories=false -o Acquire::AllowDowngradeToInsecureRepositories=false -o APT::Get::AllowUnauthenticated=false`
const aptUpdate = `apt-get ` + aptOptions + ` update --error-on=any; `
const aptInstall = `DEBIAN_FRONTEND=noninteractive apt-get ` + aptOptions + ` install -y --no-install-recommends --no-allow-unauthenticated `

func packageInstall(names []string, installGit bool) string {
	script := "set -eu; set -- '" + strings.Join(names, "' '") + "'; " + nativeInstall
	if installGit {
		script += "; git --version >/dev/null"
	}
	return script
}

// APT supports + and - action suffixes. Require exact package metadata before
// installation and verify every exact package is installed afterwards.
const aptExact = `for pkg do apt-cache show "$pkg" | grep -Fx "Package: $pkg" >/dev/null || { echo "requested exact package unavailable: $pkg" >&2; exit 1; }; done; ` +
	aptInstall + `"$@"; for pkg do dpkg-query -W -f='${Status}' "$pkg" | grep -Fx "install ok installed" >/dev/null; done; rm -rf /var/lib/apt/lists/*`

const nativeInstall = `if command -v apt-get >/dev/null 2>&1; then ` + aptGuard + aptUpdate + aptExact +
	`; elif command -v apk >/dev/null 2>&1; then apk add --no-cache "$@"; elif command -v dnf >/dev/null 2>&1; then dnf -y install "$@"; dnf clean all; elif command -v microdnf >/dev/null 2>&1; then microdnf -y install "$@"; microdnf clean all; elif command -v yum >/dev/null 2>&1; then yum -y install "$@"; yum clean all; elif command -v zypper >/dev/null 2>&1; then zypper --non-interactive install --no-recommends "$@"; zypper clean -a; elif command -v pacman >/dev/null 2>&1; then pacman -Syu --noconfirm --needed "$@"; else echo "unsupported native package manager; select a trusted image containing the requested packages and Git" >&2; exit 1; fi`

// The probe has no worker credentials, repository or network.
func needsGit(ctx context.Context, image, uid, runID string) (bool, error) {
	name := "incident-probe-" + rand.Text()
	probe := &container{name: name}
	args := []string{"run", "--rm", "--name", name, "--label", "incident.harness.worker=true", "--no-healthcheck", "--log-driver=none", "--network", "none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pull=never", "--user", uid + ":" + uid, "--workdir=/", "--entrypoint=/bin/sh"}
	if runID != "" {
		args = append(args, "--label", "incident.harness.run="+runID)
	}
	for _, key := range proxyKeys {
		args = append(args, "--env", key+"=")
	}
	args = append(args, image, "-c", "if git --version >/dev/null 2>&1; then exit 0; else exit 1; fi")
	res, err := docker(ctx, nil, contract.DefaultOutputBytes, args...)

	if err != nil || res.ExitCode != 0 && res.ExitCode != 1 {
		return false, errors.Join(err, errors.New("cannot check mandatory Git baseline"), probe.Close())
	}
	return res.ExitCode == 1, nil
}
