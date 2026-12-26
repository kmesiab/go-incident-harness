package worker

import (
	"context"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// checkoutRepositories prepares only explicitly configured repositories, recording ordinary access failures as inventory gaps.
func (c *container) checkoutRepositories(ctx context.Context) error {
	spec := c.spec
REPOS:
	for _, repo := range spec.Repositories {
		dest := path.Join(spec.Workspace, repo.Name)
		// Reserve a new directory before cloning so cleanup owns only paths
		// created by this provisioning run. Git can clone into an empty directory.
		res, err := c.execArgs(ctx, spec.Workspace, "mkdir", "--", dest)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			c.gaps = append(c.gaps, "repository "+repo.Name+": checkout destination unavailable")
			continue REPOS
		}
		// Git config and hooks within repositories are not host-trusted policy.
		gitArgs := []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
		// Use GitHub CLI's in-worker helper for a configured GitHub token; scope
		// it to the GitHub HTTPS host without placing the token in URLs or argv.
		u, _ := url.Parse(repo.URL)
		if u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") && (spec.Env["GH_TOKEN"] != "" || spec.Env["GITHUB_TOKEN"] != "") {
			gitArgs = append(gitArgs, "-c", "credential.https://github.com.helper=!gh auth git-credential")
		}
		gitArgs = append(gitArgs, "clone", "--no-recurse-submodules", "--", repo.URL, dest)
		res, err = c.execArgs(ctx, spec.Workspace, gitArgs...)
		if err != nil || res.ExitCode != 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := c.removeUnverifiedCheckout(ctx, dest, repo.Name, "clone failed"); err != nil {
				return err
			}
			continue REPOS
		}
		expected := ""
		if repo.Revision != "" {
			revision, err := c.resolveRevision(ctx, dest, repo.Revision)
			if err != nil || revision == "" {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := c.removeUnverifiedCheckout(ctx, dest, repo.Name, "requested revision unavailable"); err != nil {
					return err
				}
				continue REPOS
			}
			expected = revision
			res, err = c.execArgs(ctx, dest, "git", "-c", "core.hooksPath=/dev/null", "checkout", "--detach", revision)
			if err != nil || res.ExitCode != 0 {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := c.removeUnverifiedCheckout(ctx, dest, repo.Name, "requested checkout unavailable"); err != nil {
					return err
				}
				continue REPOS
			}
		}
		revision, err := c.readCommit(ctx, dest, "HEAD")
		if err != nil || revision == "" || (expected != "" && revision != expected) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			reason := "repository revision unavailable"
			if err == nil && revision != "" && expected != "" && revision != expected {
				reason = "checked-out revision does not match requested revision"
			}
			if err := c.removeUnverifiedCheckout(ctx, dest, repo.Name, reason); err != nil {
				return err
			}
			continue REPOS
		}
		c.revisions[repo.Name] = revision
	}
	return ctx.Err()
}

// Git metadata has its own bounded collection independent of model output size.
func (c *container) readCommit(ctx context.Context, dest, revision string) (string, error) {
	result, err := c.execArgsLimit(ctx, contract.DefaultOutputBytes, dest, "git", "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", nil
	}
	id := strings.TrimSpace(result.Stdout)
	if result.Truncated || !commitID.MatchString(id) {
		return "", errors.New("invalid git revision metadata")
	}
	return id, nil
}

func (c *container) resolveRevision(ctx context.Context, dest, revision string) (string, error) {
	id, err := c.readCommit(ctx, dest, revision)
	if id != "" || err != nil {
		return id, err
	}
	// Clone creates only the default local branch; other fetched branches
	// live under refs/remotes/origin. Prefer the original revision when it
	// resolves, such as an existing tag or commit.
	branch := strings.TrimPrefix(revision, "refs/heads/")
	return c.readCommit(ctx, dest, "refs/remotes/origin/"+branch)
}

func (c *container) removeUnverifiedCheckout(ctx context.Context, dest, name, reason string) error {
	res, err := c.execArgs(ctx, c.spec.Workspace, "rm", "-rf", "--", dest)
	if err != nil || res.ExitCode != 0 {
		return errors.Join(errors.New("repository "+name+": "+reason+"; cannot remove unverified checkout"), err)
	}
	c.gaps = append(c.gaps, "repository "+name+": "+reason)
	return nil
}
