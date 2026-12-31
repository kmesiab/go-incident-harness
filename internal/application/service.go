package application

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/engine"
	"github.com/kmesiab/go-incident-harness/internal/model"
	"github.com/kmesiab/go-incident-harness/internal/store"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

var runIDRE = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$")

type RunRequest struct {
	Event     string
	Task      string
	Approve   engine.Approval
	OnStarted func(string) error
}

func Run(ctx context.Context, c config.Config, req RunRequest) (contract.RunResult, error) {
	var empty contract.RunResult
	assignment, err := config.Assignment(req.Event, req.Task)
	if err != nil {
		return empty, err
	}
	w, key, err := c.ResolveRun()
	if err != nil {
		return empty, err
	}

	client, err := model.New(model.Config{
		Endpoint: c.Agent.Endpoint, Model: c.Agent.Model, APIKey: key,
		AllowLoopbackHTTP: c.Agent.AllowLoopbackHTTP, ReasoningEffort: c.Agent.ReasoningEffort,
	})
	if err != nil {
		return empty, err
	}
	db, err := store.New(c.StoragePath)
	if err != nil {
		return empty, err
	}
	defer db.Close()
	deps := engine.Dependencies{
		Model: client, Environment: &worker.Docker{}, Store: db,
		Sentinel:  engine.Sentinel{Mode: c.Sentinel, Approve: req.Approve},
		OnStarted: req.OnStarted,
	}
	limits := c.Limits
	instructions := c.TrustedInstructions()

	metadata := &contract.RunMetadata{
		ModelID: c.Agent.Model, OperatorInstructionsSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(instructions))),
		Timeout: limits.Timeout, MaxIterations: limits.MaxIterations,
		MaxTokens: limits.MaxTokens, MaxOutputBytes: w.MaxOutputBytes,
		WorkspaceScratchMiB: w.WorkspaceScratchMiB, TmpScratchMiB: w.TmpScratchMiB,
		ConfiguredImage: w.Image,
	}
	for _, repo := range w.Repositories {
		metadata.Repositories = append(metadata.Repositories, contract.ConfiguredRevision{Name: repo.Name, Revision: repo.Revision})
	}
	spec := engine.Spec{
		Worker: w, Instructions: instructions, Task: assignment, Metadata: metadata,
		Timeout: limits.Timeout, MaxIterations: limits.MaxIterations,
		MaxTokens: limits.MaxTokens, Secrets: []string{key},
	}
	result, err := engine.Run(ctx, deps, spec)
	if result.Finalized {
		err = errors.Join(err, writeReport(c.Output.Directory, result.RunID, result.Report))
	}
	return result, err
}

func reader(path, id string) (*store.Store, error) {
	if !runIDRE.MatchString(id) {
		return nil, errors.New("valid --run-id required")
	}
	return store.OpenReadOnly(path)
}
func Report(ctx context.Context, path, id string) (string, error) {
	db, err := reader(path, id)
	if err != nil {
		return "", err
	}
	defer db.Close()
	run, err := db.Get(ctx, id)
	if err != nil {
		return "", err
	}
	text := run.Report + "\n" + costLine(run)
	if run.CacheUsageResponses > 0 {
		text += fmt.Sprintf("\nCached input tokens: %d (reported by %d responses)", run.CachedTokens, run.CacheUsageResponses)
	}
	return text, nil
}

func costLine(r contract.RunResult) string {
	cost := r.Cost
	if cost == "" {
		return "Cost: unknown"
	}
	line := "Cost: $" + string(cost)
	if r.Uncosted > 0 {
		line += fmt.Sprintf(" (incomplete; requests without confirmed cost: %d)", r.Uncosted)
	}
	return line
}
func Replay(ctx context.Context, path, id string) ([]contract.Event, error) {
	db, err := reader(path, id)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.Events(ctx, id)
}

// writeReport preserves the authoritative report from SQLite as a separate
// owner-readable file. Publish only after the temporary file is complete;
// linking cannot overwrite an existing report or follow a destination symlink.
func writeReport(dir, id, report string) error {
	if !runIDRE.MatchString(id) {
		return errors.New("invalid run ID")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("report directory must be a private directory (0700)")
	}
	file, err := os.CreateTemp(dir, ".report-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(report)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), filepath.Join(dir, id+".md"))
}
