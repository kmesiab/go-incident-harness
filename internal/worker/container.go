package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const cleanupTimeout = 20 * time.Second

var proxyKeys = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "ftp_proxy"}

type container struct {
	name            string
	spec            contract.WorkerSpec
	revisions       map[string]string
	gaps            []string
	imageProvenance string
	mu              sync.Mutex
	closed          bool
}

func newContainerName(prefix string) (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(id[:]), nil
}

// start owns the temporary credential handoff for the Docker invocation.
func (c *container) start(ctx context.Context, uid string) (err error) {
	args := c.runArgs(uid)
	if len(c.spec.Env) > 0 {
		envFile, fileErr := writeEnvironmentFile(c.spec.Env)
		if fileErr != nil {
			return fileErr
		}
		defer func() {
			if e := os.Remove(envFile); e != nil {
				err = errors.Join(err, errors.New("cannot remove private environment file"))
			}
		}()
		args = append(args, "--env-file", envFile)
	}
	args = append(args, c.spec.Image, "-c", "exec sleep 86400000")
	result, err := docker(ctx, contract.DefaultOutputBytes, args...)
	if err != nil || result.ExitCode != 0 {
		message := fmt.Sprintf("docker run failed (exit %d)", result.ExitCode)
		// The engine redacts complete diagnostics before displaying or storing
		// them. An incomplete stream may contain only part of a secret.
		switch {
		case result.Truncated:
			message += ": output truncated; diagnostics withheld"
		case err != nil:
			message += ": could not collect complete diagnostics"
		case strings.TrimSpace(result.Stderr) != "":
			message += ": " + strings.TrimSpace(result.Stderr)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", message, err)
		}
		return errors.New(message)
	}
	return nil
}

func (c *container) runArgs(uid string) []string {
	spec := c.spec
	args := []string{"run", "--no-healthcheck", "--log-driver=none", "--detach", "--name", c.name, "--label", "incident.harness.worker=true", "--network", spec.Network, "--user", uid + ":" + uid, "--security-opt=no-new-privileges", "--workdir", spec.Workspace, "--env", "HOME=" + contract.WorkerWorkspace, "--init", "--pull=never", "--entrypoint=" + spec.Shell}
	// Root uses the ordinary disposable writable container filesystem.
	// CPU, RAM, process, file and disk quotas belong to the operator's Docker
	// host policy, not the investigation harness.
	// The optional nonroot, read-only workstation has bounded writable scratch.
	// Root mode uses the operator-managed container filesystem instead.
	if spec.User != contract.WorkerUserRoot {
		workspace := fmt.Sprintf("%s:rw,nosuid,nodev,exec,size=%dm,uid=%s,gid=%s,mode=0700", contract.WorkerWorkspace, spec.WorkspaceScratchMiB, uid, uid)
		tmp := fmt.Sprintf("/tmp:rw,nosuid,nodev,exec,size=%dm,mode=1777", spec.TmpScratchMiB)
		args = append(args, "--read-only", "--cap-drop=ALL", "--tmpfs", workspace, "--tmpfs", tmp)
	}

	if spec.RunID != "" {
		args = append(args, "--label", "incident.harness.run="+spec.RunID)
	}
	// Docker clients can inject host proxy config implicitly: explicitly blank all proxy keys unless operator supplied.
	for _, key := range proxyKeys {
		if _, ok := spec.Env[key]; !ok {
			args = append(args, "--env", key+"=")
		}
	}
	if spec.Env["GH_TOKEN"] != "" || spec.Env["GITHUB_TOKEN"] != "" {
		args = append(args, "--env", "GIT_CONFIG_COUNT=2",
			"--env", "GIT_CONFIG_KEY_0=credential.helper", "--env", "GIT_CONFIG_VALUE_0=",
			"--env", "GIT_CONFIG_KEY_1=credential.https://github.com.helper", "--env", "GIT_CONFIG_VALUE_1=!gh auth git-credential")
	}
	return args
}

// writeEnvironmentFile transfers credentials by private file, never CLI arguments.
func writeEnvironmentFile(env map[string]string) (path string, err error) {
	f, err := os.CreateTemp("", "incident-env-*")
	if err != nil {
		return "", errors.New("cannot create private worker environment file")
	}
	name := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			if e := os.Remove(name); e != nil {
				err = errors.Join(err, errors.New("cannot remove private environment file"))
			}
		}
	}()
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, err = fmt.Fprintf(f, "%s=%s\n", key, env[key]); err != nil {
			return "", errors.New("cannot write worker environment file")
		}
	}
	if err = f.Close(); err != nil {
		return "", errors.New("cannot close worker environment file")
	}
	return name, nil
}

// initialize verifies baseline runtime tools before model use.
func (c *container) initialize(ctx context.Context) error {
	spec := c.spec
	// Verify Git as the actual runtime user before any checkout or model call.
	git, err := c.execArgs(ctx, spec.Workspace, spec.Shell, "-c", "git --version")
	if err != nil || git.ExitCode != 0 {
		return errors.New("mandatory Git baseline unavailable in worker or configured shell cannot execute")
	}
	if spec.Env["GH_TOKEN"] != "" || spec.Env["GITHUB_TOKEN"] != "" {
		gh, err := c.execArgs(ctx, spec.Workspace, spec.Shell, "-c", "command -v gh >/dev/null 2>&1")
		if err != nil || gh.ExitCode != 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("configured GitHub token requires the gh credential helper in the worker image")
		}
	}
	return nil
}

func (c *container) execArgs(ctx context.Context, cwd string, args ...string) (contract.Result, error) {
	return c.execArgsLimit(ctx, c.spec.MaxOutputBytes, cwd, args...)
}
func (c *container) execArgsLimit(ctx context.Context, limit int, cwd string, args ...string) (contract.Result, error) {
	return c.execArgsMode(ctx, limit, false, cwd, args...)
}

func (c *container) execArgsMode(ctx context.Context, limit int, independentStreams bool, cwd string, args ...string) (contract.Result, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return contract.Result{}, errors.New("worker closed")
	}
	argv := append([]string{"exec", "--workdir", cwd, c.name}, args...)
	result, err := dockerInputMode(ctx, limit, nil, independentStreams, argv...)
	// The provisioning/run owner closes the worker after durable audit.
	// Canceling a single exec must not destroy earlier captured evidence.
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, err
}
func (c *container) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	res, err := docker(ctx, contract.DefaultOutputBytes, "rm", "--force", "--volumes", c.name)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 && !strings.Contains(res.Stderr, "No such container") {
		return fmt.Errorf("docker cleanup failed (exit %d)", res.ExitCode)
	}
	c.closed = true
	return nil
}

var _ contract.Worker = (*container)(nil)
