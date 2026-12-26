// Package memory opens the configured incident memory service.
// The CLI and engine consume this service without choosing a storage implementation.
package memory

import (
	"context"
	"fmt"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

// Reader exposes incident evidence retrieval without mutation methods.
type Reader interface {
	Get(context.Context, string) (contract.RunResult, error)
	Events(context.Context, string) ([]contract.Event, error)
	Close() error
}

// Service adds write operations to the reader contract.
type Service interface {
	Reader
	contract.Store
}

// Open opens configured memory, creating it when necessary.
func Open(cfg config.Memory) (Service, error) {
	return open(cfg, false)
}

// OpenReadOnly opens existing memory without creating or changing its schema.
func OpenReadOnly(cfg config.Memory) (Reader, error) {
	return open(cfg, true)
}

func open(cfg config.Memory, readOnly bool) (Service, error) {
	if cfg.Driver != contract.StorageDriverSQLite {
		return nil, fmt.Errorf("unsupported memory driver %q", cfg.Driver)
	}
	var result *store.Store
	var err error
	if readOnly {
		result, err = store.OpenReadOnly(cfg.Path)
	} else {
		result, err = store.New(cfg.Path)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
