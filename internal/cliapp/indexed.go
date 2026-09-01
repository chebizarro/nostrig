package cliapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// IndexedReadRequest is CLI-neutral workspace/config input. Callers decide
// which environment variables and explicit flags are visible through LookupEnv
// and Overrides.
type IndexedReadRequest struct {
	StartDir        string
	LookupEnv       workspace.LookupEnv
	Discovery       *workspace.Discovery
	SkipDiscovery   bool
	Overrides       workspace.Overrides
	Timeout         time.Duration
	AllowIncomplete bool
}

// ResolvedIndexedRead is canonical invocation configuration for one indexed
// operation. It contains no renderer state.
type ResolvedIndexedRead struct {
	RepositoryAddr  string
	IndexPath       string
	Relays          []string
	Timeout         time.Duration
	AllowIncomplete bool
	Workspace       *workspace.Discovery
}

func ResolveIndexedRead(request IndexedReadRequest) (ResolvedIndexedRead, error) {
	resolved, err := workspace.Resolve(workspace.ResolveOptions{
		StartDir: request.StartDir, LookupEnv: request.LookupEnv, Discovery: request.Discovery,
		SkipDiscovery: request.SkipDiscovery, Overrides: request.Overrides,
	})
	if err != nil {
		return ResolvedIndexedRead{}, err
	}
	return ResolvedIndexedRead{
		RepositoryAddr:  resolved.RepositoryAddr,
		IndexPath:       resolved.IndexPath,
		Relays:          append([]string(nil), resolved.Relays...),
		Timeout:         request.Timeout,
		AllowIncomplete: request.AllowIncomplete,
		Workspace:       resolved.Workspace,
	}, nil
}

// WithIndexedStore validates a resolved request, opens one read-only store for
// the bounded invocation, and guarantees that the handle is closed before
// returning. The callback must not retain store.
func (r *Runtime) WithIndexedStore(ctx context.Context, resolved ResolvedIndexedRead, fn func(context.Context, indexstore.Store) error) error {
	if fn == nil {
		return Usage("indexed_callback_required", fmt.Errorf("indexed read callback is required"))
	}
	if strings.TrimSpace(resolved.RepositoryAddr) == "" {
		return Usage("repository_required", fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}
	if strings.TrimSpace(resolved.IndexPath) == "" {
		return Incomplete("index_required", "initialize the workspace or provide --index-db/MANIFEST_INDEX_DB", fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required"))
	}
	if resolved.Timeout <= 0 {
		return Usage("timeout_invalid", fmt.Errorf("--timeout must be positive"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	bounded, cancel := context.WithTimeout(ctx, resolved.Timeout)
	defer cancel()

	if r == nil {
		r = NewRuntime(Dependencies{})
	}
	store, err := r.storeOpener.OpenReadOnly(bounded, strings.TrimSpace(resolved.IndexPath))
	if err != nil {
		if errors.Is(err, indexstore.ErrIntegrityViolation) || errors.Is(err, indexstore.ErrCorruptCanonicalJSON) || errors.Is(err, indexstore.ErrCorruptReplayBasis) {
			return Integrity("index_integrity", err)
		}
		return Incomplete("index_unavailable", "run the Manifest indexer and retry", fmt.Errorf("open task index: %w", err))
	}
	defer store.Close()
	return fn(bounded, store)
}
