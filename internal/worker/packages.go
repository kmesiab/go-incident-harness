package worker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// preparePackages derives a local cacheable image from the resolved, approved
// base ID. No checkout, build context, worker environment, secrets, mounts, or
// model-generated commands are passed to the build. The caller already resolved
// the immutable ID and checked its volumes.
func preparePackages(ctx context.Context, baseID string, packages []string, installGit bool) (string, error) {
	if err := contract.ValidatePackages(packages); err != nil {
		return "", err
	}
	if !imageID.MatchString(baseID) {
		return "", errors.New("invalid approved worker base image ID")
	}
	if len(packages) == 0 && !installGit {
		return baseID, nil
	}
	// A content-derived local alias lets Docker's standard builder use the
	// locally approved image and its layer cache, instead of resolving a tag
	// that an operator might have replaced since inspection.
	alias := "incident-harness-approved-base:" + strings.TrimPrefix(baseID, "sha256:")
	result, err := docker(ctx, contract.DefaultOutputBytes, "image", "tag", baseID, alias)
	if err != nil || result.ExitCode != 0 {
		return "", errors.New("cannot prepare local approved image alias")
	}
	names := append([]string(nil), packages...)
	if installGit {
		for _, baseline := range []string{"git", "ca-certificates"} {
			if !slices.Contains(names, baseline) {
				names = append(names, baseline)
			}
		}
	}
	sort.Strings(names)
	recipe := fmt.Sprintf("FROM %s\nUSER root\nSHELL [\"/bin/sh\", \"-c\"]\n", alias)
	recipe += "RUN " + packageInstall(names, installGit) + "\n"
	recipe += "USER 10001:10001\n"
	args := []string{"build", "--quiet", "--pull=false", "--network=default"}
	// Docker client proxy config otherwise supplies build args implicitly.
	for _, key := range proxyKeys {
		args = append(args, "--build-arg", key+"=")
	}
	args = append(args, "-")
	result, err = dockerInput(ctx, contract.DefaultOutputBytes, strings.NewReader(recipe), args...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	derivedID := strings.TrimSpace(result.Stdout)
	if err != nil || result.ExitCode != 0 || !imageID.MatchString(derivedID) {
		message := "configured extra packages build failed"
		if installGit {
			message = "mandatory Git baseline provisioning failed"
		}
		// The engine redacts this diagnostic before it reaches the record.
		// A truncated or interrupted stream may contain only part of a secret.
		switch {
		case result.Truncated:
			message += ": build output truncated; diagnostics withheld"
		case err != nil:
			message += ": could not collect complete build diagnostics"
		case strings.TrimSpace(result.Stderr) != "":
			message += ": " + strings.TrimSpace(result.Stderr)
		case result.ExitCode != 0:
			message += fmt.Sprintf(" (exit %d)", result.ExitCode)
		default:
			message += ": missing derived image ID"
		}
		return "", errors.New(message)
	}
	return derivedID, nil
}

// APT must not use insecure repository overrides or unauthenticated acquisition.
const aptGuard = `if grep -qERi '(trusted|allow-insecure|allow-weak|allow-downgrade-to-insecure)[[:space:]]*[:=][[:space:]]*(yes|true|1)([][:space:]]|$)' /etc/apt/sources.list /etc/apt/sources.list.d 2>/dev/null; then echo "insecure APT source override rejected" >&2; exit 1; fi; `
const aptOptions = `-o Acquire::AllowInsecureRepositories=false -o Acquire::AllowDowngradeToInsecureRepositories=false -o APT::Get::AllowUnauthenticated=false`
const aptUpdate = `apt-get ` + aptOptions + ` update --error-on=any; `
const aptInstall = `DEBIAN_FRONTEND=noninteractive apt-get ` + aptOptions + ` install -y --no-install-recommends --no-allow-unauthenticated `

// Select the package manager already present in the operator-selected image.
// Both baseline Git and explicit extras follow the same native installation
// path. The names have passed ValidatePackages; positional arguments prevent
// package names from becoming shell syntax.
func packageInstall(names []string, installGit bool) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, "'"+name+"'")
	}
	script := "set -eu; set -- " + strings.Join(quoted, " ") + "; " + nativeInstall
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

// needsGit checks an approved image with a disconnected, read-only probe before
// any worker env or repository is provisioned. Exit 1 is the explicit missing
// Git case; Docker/runtime failures are not interpreted as missing packages.
func needsGit(ctx context.Context, image, uid, runID string) (bool, error) {
	name, err := newContainerName("incident-probe-")
	if err != nil {
		return false, err
	}
	probe := &container{name: name}
	args := []string{"run", "--rm", "--name", name, "--label", "incident.harness.worker=true", "--no-healthcheck", "--log-driver=none", "--network", "none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pull=never", "--user", uid + ":" + uid, "--workdir=/", "--entrypoint=/bin/sh"}
	if runID != "" {
		args = append(args, "--label", "incident.harness.run="+runID)
	}
	for _, key := range proxyKeys {
		args = append(args, "--env", key+"=")
	}
	args = append(args, image, "-c", "if git --version >/dev/null 2>&1; then exit 0; else exit 1; fi")
	res, err := docker(ctx, contract.DefaultOutputBytes, args...)
	if ctx.Err() != nil {
		return false, errors.Join(ctx.Err(), probe.Close())
	}
	if err != nil || (res.ExitCode != 0 && res.ExitCode != 1) {
		return false, errors.Join(errors.New("cannot check mandatory Git baseline; worker image must provide a runnable /bin/sh"), probe.Close())
	}
	return res.ExitCode == 1, nil
}
