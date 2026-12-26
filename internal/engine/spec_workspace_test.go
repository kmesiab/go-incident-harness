package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestInvalidWorkerWorkspaceRejectedBeforeStartedEvent(t *testing.T) {
	for _, workspace := range []string{"/tmp", "/workspace/nested", "/workspace/../workspace", "/", "", "workspace"} {
		t.Run(workspace, func(t *testing.T) {
			spec := baseSpec()
			spec.Worker.Workspace = workspace
			s := &fakeStore{}
			d := Dependencies{
				Store: s,
				Environment: envFn(func(context.Context, contract.WorkerSpec) (contract.Worker, error) {
					t.Fatal("invalid workspace reached provisioning")
					return nil, nil
				}),
				Model: modelFn(func(context.Context, contract.Input) (contract.Decision, error) {
					t.Fatal("invalid workspace reached model")
					return contract.Decision{}, nil
				}),
				OnStarted: func(string) error {
					t.Fatal("invalid workspace announced a started run")
					return nil
				},
			}
			r, err := Run(context.Background(), d, spec)
			if err == nil || !strings.Contains(err.Error(), "workspace must be /workspace") || r.RunID != "" || len(s.events) != 0 || s.finalCalls != 0 {
				t.Fatalf("invalid workspace produced run side effects: result=%+v store=%+v err=%v", r, s, err)
			}
		})
	}
}
