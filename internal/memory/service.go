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
type Service interface {
	Reader
	contract.Store
}

func Open(cfg config.Memory) (Service, error)        { return open(cfg, store.New) }
func OpenReadOnly(cfg config.Memory) (Reader, error) { return open(cfg, store.OpenReadOnly) }

func open(cfg config.Memory, connect func(string) (*store.Store, error)) (Service, error) {
	if cfg.Driver != contract.StorageDriverSQLite {
		return nil, errors.New("unsupported memory driver")
	}
	db, err := connect(cfg.Path)
	if err != nil {
		return nil, err
	}
	return db, nil
}
