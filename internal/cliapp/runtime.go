package cliapp

import (
	"context"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

// StoreOpener is the invocation-scoped read-store construction seam used by
// shared query services and tests.
type StoreOpener interface {
	OpenReadOnly(context.Context, string) (indexstore.Store, error)
}

// Clock is injectable so shared services do not read wall time implicitly.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

type sqliteStoreOpener struct{}

func (sqliteStoreOpener) OpenReadOnly(ctx context.Context, path string) (indexstore.Store, error) {
	return indexsqlite.OpenReadOnly(ctx, path, indexsqlite.Options{})
}

// Dependencies contains process-external seams. Zero values select safe
// production defaults.
type Dependencies struct {
	StoreOpener StoreOpener
	Clock       Clock
}

// Runtime is invocation-scoped. It owns no background goroutines and callers
// must not retain stores passed to callbacks.
type Runtime struct {
	storeOpener StoreOpener
	clock       Clock
}

func NewRuntime(dependencies Dependencies) *Runtime {
	opener := dependencies.StoreOpener
	if opener == nil {
		opener = sqliteStoreOpener{}
	}
	clock := dependencies.Clock
	if clock == nil {
		clock = systemClock{}
	}
	return &Runtime{storeOpener: opener, clock: clock}
}

func (r *Runtime) Now() time.Time {
	if r == nil || r.clock == nil {
		return systemClock{}.Now()
	}
	return r.clock.Now()
}
