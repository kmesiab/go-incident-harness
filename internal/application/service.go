// Package application owns the investigation use cases and their resource
// lifecycle. The CLI supplies operator input and presents the results.
package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/engine"
	"github.com/kmesiab/go-incident-harness/internal/memory"
	"github.com/kmesiab/go-incident-harness/internal/model"
	"github.com/kmesiab/go-incident-harness/internal/worker"
)

var runIDRE = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$")

func ValidRunID(id string) bool { return runIDRE.MatchString(id) }

// Service uses the configured services. Validation opens neither Docker nor
// the evidence database and does not resolve credentials.
type Service struct {
	cfg config.Config
}

func New(cfg config.Config) (*Service, error) {
	if err := contract.ValidateWorkerSpec(cfg.WorkerSpec()); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg}, nil
}

type RunRequest struct {
	Event      string
	Task       string
	Approve    engine.Approval
	OnStarted  func(string) error
	OnFinished func(id, status string) error
}

func (s *Service) Run(ctx context.Context, req RunRequest) (contract.RunResult, error) {
	c := s.cfg
	assignment, err := config.Assignment(req.Event, req.Task)
	if err != nil {
		return contract.RunResult{}, err
	}
	workerSpec, key, err := c.ResolveRun()
	if err != nil {
		return contract.RunResult{}, err
	}
	// Normalize once at the application boundary for execution and provenance.
	workerSpec = contract.DefaultWorkerSpec(workerSpec)
	client, err := model.New(model.Config{
		Endpoint: c.Agent.Endpoint, Model: c.Agent.Model, APIKey: key,
		AllowLoopbackHTTP: c.Agent.AllowLoopbackHTTP,
	})
	if err != nil {
		return contract.RunResult{}, err
	}
	if err := contract.ValidateWorkerSpec(workerSpec); err != nil {
		return contract.RunResult{}, err
	}
	db, err := memory.Open(c.Memory)
	if err != nil {
		return contract.RunResult{}, err
	}
	defer db.Close()
	deps := engine.Dependencies{
		Model:       client,
		Environment: worker.New(),
		Store:       db,
		Sentinel:    engine.Sentinel{Mode: c.Sentinel, Approve: req.Approve},
		OnStarted:   req.OnStarted,
	}
	instructions := c.TrustedInstructions()
	digest := sha256.Sum256([]byte(instructions))
	metadata := &contract.RunMetadata{
		ModelID: c.Agent.Model, OperatorInstructionsSHA256: hex.EncodeToString(digest[:]),
		Timeout: c.Limits.Timeout, MaxIterations: c.Limits.MaxIterations,
		MaxTokens: c.Limits.MaxTokens, MaxOutputBytes: workerSpec.MaxOutputBytes,
		WorkspaceScratchMiB: workerSpec.WorkspaceScratchMiB, TmpScratchMiB: workerSpec.TmpScratchMiB,
		ConfiguredImage: workerSpec.Image,
	}
	for _, repo := range workerSpec.Repositories {
		metadata.Repositories = append(metadata.Repositories, contract.ConfiguredRevision{Name: repo.Name, Revision: repo.Revision})
	}
	spec := engine.Spec{
		Worker: workerSpec, Instructions: instructions, Task: assignment, Metadata: metadata,
		Timeout: c.Limits.Timeout, MaxIterations: c.Limits.MaxIterations,
		MaxTokens: c.Limits.MaxTokens, Secrets: []string{key},
	}
	result, err := engine.Run(ctx, deps, spec)
	// Notify the caller before exporting. Export only a successfully finalized
	// database record, even if notification fails.
	if result.RunID != "" {
		var notifyErr error
		if req.OnFinished != nil {
			notifyErr = req.OnFinished(result.RunID, string(result.Status))
		}
		err = errors.Join(err, notifyErr)
		if result.Finalized {
			err = errors.Join(err, writeReport(c.Output.Directory, result.RunID, result.Report))
		}
	}
	return result, err
}

func Report(ctx context.Context, cfg config.Memory, id string) (string, error) {
	if !ValidRunID(id) {
		return "", errors.New("valid --run-id required")
	}
	db, err := memory.OpenReadOnly(cfg)
	if err != nil {
		return "", err
	}
	defer db.Close()
	run, err := db.Get(ctx, id)
	return run.Report, err
}

func Replay(ctx context.Context, cfg config.Memory, id string) ([]contract.Event, error) {
	if !ValidRunID(id) {
		return nil, errors.New("valid --run-id required")
	}
	db, err := memory.OpenReadOnly(cfg)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.Events(ctx, id)
}
