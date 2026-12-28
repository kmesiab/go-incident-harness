package worker

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func (c *container) Inventory(ctx context.Context) (contract.Inventory, error) {
	inv := contract.Inventory{Workspace: c.spec.Workspace, RepositoryDescriptions: map[string]string{}, Tools: map[string]string{}, Revisions: maps.Clone(c.revisions), Access: append([]string{}, c.gaps...)}
	// Read the actual worker distribution without assuming a custom image is Debian.
	osRelease, err := c.exec(ctx, c.spec.Workspace, c.spec.Shell, "-c", `if test -r /etc/os-release; then grep -m1 "^PRETTY_NAME=" /etc/os-release | cut -d= -f2-; fi; :`)
	if err != nil {
		return inv, err
	}
	distro := cmp.Or(strings.Trim(osRelease, `"`), "Linux (distribution unverified)")
	inv.Environment = distro + "; standard Unix CLI, shell " + c.spec.Shell + "; network policy " + c.spec.Network + c.imageProvenance
	for _, repo := range c.spec.Repositories {
		if _, checkedOut := c.revisions[repo.Name]; checkedOut && strings.TrimSpace(repo.Description) != "" {
			inv.RepositoryDescriptions[repo.Name] = repo.Description
		}
	}
	for _, name := range c.spec.Tools {
		res, _ := c.exec(ctx, c.spec.Workspace, c.spec.Shell, "-c", `command -v -- "$1"`, "inventory", name)
		inv.Tools[name] = cmp.Or(res, "unavailable")
	}
	for name := range c.spec.Env {
		inv.Access = append(inv.Access, "environment key configured: "+name+" (access unverified)")
	}
	sort.Strings(inv.Access)
	return inv, ctx.Err()
}

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (c *container) checkoutRepositories(ctx context.Context) error {
	for _, repo := range c.spec.Repositories {
		dest := path.Join(c.spec.Workspace, repo.Name)
		prefix := "repository " + repo.Name + ": "
		if _, err := c.exec(ctx, c.spec.Workspace, "mkdir", "--", dest); err != nil {
			c.gaps = append(c.gaps, prefix+"checkout destination unavailable")
			continue
		}
		if reason := c.checkout(ctx, dest, repo); reason != "" {
			if _, err := c.exec(ctx, c.spec.Workspace, "rm", "-rf", "--", dest); err != nil {
				return errors.New(prefix + reason + "; cannot remove unverified checkout")
			}
			c.gaps = append(c.gaps, prefix+reason)
		}
	}
	return ctx.Err()
}
func (c *container) checkout(ctx context.Context, dest string, r contract.Repository) string {
	args := []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	u, _ := url.Parse(r.URL)
	if c.github() && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") {
		args = append(args, "-c", "credential.https://github.com.helper=!gh auth git-credential")
	}
	if _, err := c.exec(ctx, c.spec.Workspace, append(args, "clone", "--no-recurse-submodules", "--", r.URL, dest)...); err != nil {
		return "clone failed"
	}
	resolve := func(rev string) (string, error) {
		return c.exec(ctx, dest, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	}
	var want string
	if r.Revision != "" {
		var err error
		want, err = resolve(r.Revision)
		if errors.Is(err, errExit) {
			want, err = resolve("refs/remotes/origin/" + strings.TrimPrefix(r.Revision, "refs/heads/"))
		}
		if err != nil || !commitID.MatchString(want) {
			return "requested revision unavailable"
		}
		if _, err = c.exec(ctx, dest, "git", "-c", "core.hooksPath=/dev/null", "checkout", "--detach", want); err != nil {
			return "requested checkout unavailable"
		}
	}
	got, err := resolve("HEAD")
	if err != nil || !commitID.MatchString(got) {
		return "repository revision unavailable"
	}
	if want != "" && got != want {
		return "checked-out revision does not match requested revision"
	}
	c.revisions[r.Name] = got
	return ""
}
