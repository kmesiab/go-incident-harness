package memory

import (
	"context"
	"errors"

	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

type Reader interface {
	Get(context.Context, string) (contract.RunResult, error)
	Events(context.Context, string) ([]contract.Event, error)
	Close() error
}

func Open(cfg config.Memory) (*store.Store, error) {
	if cfg.Driver != contract.StorageDriverSQLite {
		return nil, errors.New("unsupported memory driver")
	}
	return store.New(cfg.Path)
}
func OpenReadOnly(cfg config.Memory) (Reader, error) {
	if cfg.Driver != contract.StorageDriverSQLite {
		return nil, errors.New("unsupported memory driver")
	}
	db, err := store.OpenReadOnly(cfg.Path)
	if err != nil {
		return nil, err
	}
	return db, nil
}
