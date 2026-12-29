package worker

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

type Docker struct{}

type container struct {
	name            string
	imageProvenance string
	network         string
	external        bool
	spec            contract.WorkerSpec
	revisions       map[string]string
	gaps            []string
	closed          atomic.Bool
}

func (*Docker) Provision(ctx context.Context, s contract.WorkerSpec) (contract.Worker, error) {
	s = contract.DefaultWorkerSpec(s)
	if err := contract.ValidateWorkerSpec(s); err != nil {
		return nil, err
	}
	if s.Container != "" {
		return attach(ctx, s)
	}
	if s.Network != contract.NetworkNone {
		network, err := checked(ctx, nil, "network", "inspect", "--format", "{{.Name}} {{.Driver}}", s.Network)
		fields := strings.Fields(network)
		if err != nil || len(fields) != 2 || fields[0] != s.Network || fields[1] == "host" || fields[1] == "null" {
			return nil, errors.New("operator-managed network is unavailable or unsafe")
		}
	}
	uid := "10001"
	if s.User == contract.WorkerUserRoot {
		uid = "0"
	}
	provenance, err := prepareImage(ctx, &s, uid)
	if err != nil {
		return nil, err
	}
	c := &container{name: "incident-" + rand.Text(), spec: s, imageProvenance: provenance, network: "network policy " + s.Network, revisions: map[string]string{}}
	if err = c.start(ctx, uid); err == nil {
		err = c.checkoutRepositories(ctx)
	}
	if err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return c, nil
}

var proxyKeys = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "ftp_proxy"}

func (c *container) runArgs(mode, uid string) []string {
	args := []string{"run", "--no-healthcheck", "--log-driver=none", mode, "--name", c.name,
		"--label", "incident.harness.worker=true", "--user", uid + ":" + uid,
		"--security-opt=no-new-privileges", "--pull=never"}
	if id := c.spec.RunID; id != "" {
		args = append(args, "--label", "incident.harness.run="+id)
	}
	for _, key := range proxyKeys {
		if _, ok := c.spec.Env[key]; !ok {
			args = append(args, "--env", key+"=")
		}
	}
	return args
}

func (c *container) github() bool {
	return c.spec.Env["GH_TOKEN"] != "" || c.spec.Env["GITHUB_TOKEN"] != ""
}

func (c *container) start(ctx context.Context, uid string) (err error) {
	s := c.spec
	args := append(c.runArgs("--detach", uid), "--init", "--network", s.Network,
		"--workdir", s.Workspace, "--env", "HOME="+contract.WorkerWorkspace, "--entrypoint="+s.Shell)
	if uid != "0" {
		args = append(args, "--read-only", "--cap-drop=ALL",
			"--tmpfs", fmt.Sprintf("/workspace:rw,nosuid,nodev,exec,size=%dm,uid=10001,gid=10001,mode=0700", s.WorkspaceScratchMiB),
			"--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,exec,size=%dm,mode=1777", s.TmpScratchMiB))
	}
	if c.github() {
		args = append(args, "--env", "GIT_CONFIG_COUNT=2",
			"--env", "GIT_CONFIG_KEY_0=credential.helper", "--env", "GIT_CONFIG_VALUE_0=",
			"--env", "GIT_CONFIG_KEY_1=credential.https://github.com.helper", "--env", "GIT_CONFIG_VALUE_1=!gh auth git-credential")
	}
	if len(s.Env) > 0 {
		f, e := os.CreateTemp("", "incident-env-*")
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, f.Close(), os.Remove(f.Name())) }()
		for key, value := range s.Env {
			if _, e = fmt.Fprintf(f, "%s=%s\n", key, value); e != nil {
				return e
			}
		}
		args = append(args, "--env-file", f.Name())
	}
	if _, err = checked(ctx, nil, append(args, s.Image, "-c", "exec sleep 86400000")...); err != nil {
		return err
	}
	if len(s.Repositories) > 0 {
		if _, err = c.exec(ctx, s.Workspace, "git", "--version"); err != nil {
			return errors.New("repository checkout requires Git")
		}
	}
	if c.github() {
		if _, err = c.exec(ctx, s.Workspace, s.Shell, "-c", "command -v gh"); err != nil {
			return errors.New("configured GitHub token requires the gh credential helper")
		}
	}
	return nil
}

func (c *container) exec(ctx context.Context, cwd string, args ...string) (string, error) {
	return checked(ctx, nil, append([]string{"exec", "--workdir", cwd, c.name}, args...)...)
}

func (c *container) Close() error {
	if c.closed.Swap(true) || c.external {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := checked(ctx, nil, "rm", "--force", "--volumes", c.name)
	if err != nil && !strings.Contains(err.Error(), "No such container") {
		c.closed.Store(false)
		return err
	}
	return nil
}

// Keep the two streams independent until redaction. Always drain excess.
type bounded struct {
	data      []byte
	max       int
	truncated bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := min(len(p), b.max-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

func docker(ctx context.Context, input io.Reader, limit int, args ...string) (contract.Result, error) {
	out, diag := &bounded{max: limit}, &bounded{max: limit}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, out, diag
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	r := contract.Result{Stdout: string(out.data), Stderr: string(diag.data), Truncated: out.truncated || diag.truncated, ExitCode: cmd.ProcessState.ExitCode()}
	if _, ok := err.(*exec.ExitError); ok {
		err = nil
	}
	return r, cmp.Or(ctx.Err(), err)
}

var errExit = errors.New("docker command failed")

func checked(ctx context.Context, input io.Reader, args ...string) (string, error) {
	r, err := docker(ctx, input, contract.DefaultOutputBytes, args...)
	if err != nil {
		return "", err
	}
	if r.Truncated {
		return "", fmt.Errorf("%s output truncated; diagnostics withheld", args[0])
	}
	if r.ExitCode != 0 {
		msg := strings.TrimSpace(r.Stderr)
		if args[0] == "build" && msg != "" {
			return "", errors.New(msg)
		}
		if args[0] == "run" {
			return "", fmt.Errorf("docker run failed (exit %d): %s", r.ExitCode, msg)
		}
		return "", fmt.Errorf("%w (exit %d): %s", errExit, r.ExitCode, msg)
	}
	return strings.TrimSpace(r.Stdout), nil
}
