package engine

import (
	"errors"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func validate(spec Spec, deps Dependencies) error {
	if err := deps.Sentinel.Mode.Validate(); err != nil {
		return err
	}
	if deps.Model == nil || deps.Environment == nil || deps.Store == nil {
		return errors.New("model, environment and store are required")
	}
	if strings.TrimSpace(spec.Task) == "" || strings.TrimSpace(spec.Instructions) == "" {
		return errors.New("task and trusted instructions are required")
	}
	if spec.Timeout <= 0 || spec.MaxIterations <= 0 || spec.MaxTokens < 0 {
		return errors.New("positive time and iteration limits and a nonnegative optional token limit required")
	}
	if spec.Worker.Workspace != contract.WorkerWorkspace {
		return errors.New("worker workspace must be /workspace")
	}
	if spec.Worker.MaxOutputBytes <= 0 {
		return errors.New("positive output limit required")
	}
	workerValues := []string{spec.Worker.Image, spec.Worker.Workspace, spec.Worker.Shell, spec.Worker.Network}
	workerValues = append(workerValues, spec.Worker.Tools...)
	workerValues = append(workerValues, spec.Worker.Packages...)
	for k, v := range spec.Worker.Env {
		workerValues = append(workerValues, k, v)
	}
	for _, repo := range spec.Worker.Repositories {
		workerValues = append(workerValues, repo.Name, repo.URL, repo.Description, repo.Revision)
	}
	for _, secret := range spec.Secrets {
		if secret == "" {
			continue
		}
		for _, value := range workerValues {
			if contract.ContainsHostSecret(value, secret) {
				return errors.New("worker configuration contains a host-only secret")
			}
		}
	}
	return nil
}
