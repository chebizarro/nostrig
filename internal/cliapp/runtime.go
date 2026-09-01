package cliapp

import (
	"context"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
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

// QueueStore is the durable client mutation queue seam.
//
// It is deliberately the exact surface of *mutationqueue.Store: the queue owns
// its own state machine and integrity rules, and a test double that widened or
// narrowed them would prove something about the double rather than about the
// product.
type QueueStore interface {
	Enqueue(context.Context, mutationqueue.Entry) (mutationqueue.Entry, bool, error)
	Get(context.Context, string) (mutationqueue.Entry, error)
	List(context.Context, mutationqueue.Filter) ([]mutationqueue.Entry, error)
	Rebase(context.Context, string, mutationqueue.Entry) (mutationqueue.Entry, error)
	BeginAttempt(context.Context, string, uint64, mutationqueue.AttemptLease) (mutationqueue.Entry, error)
	RecordPublication(context.Context, string, uint64, string, mutationqueue.Publication) (mutationqueue.Entry, error)
	RecordAcknowledgement(context.Context, string, uint64, string, mutationqueue.Acknowledgement) (mutationqueue.Entry, error)
	RecordConflict(context.Context, string, uint64, string, mutationqueue.SafeError) (mutationqueue.Entry, error)
	RecordRejection(context.Context, string, uint64, string, mutationqueue.SafeError) (mutationqueue.Entry, error)
	RecordAttemptFailure(context.Context, string, uint64, string, mutationqueue.SafeError) (mutationqueue.Entry, error)
	MarkMaterialized(context.Context, string, uint64, mutationqueue.MaterializationEvidence) (mutationqueue.Entry, error)
}

// MutationQueueFactory opens the workspace-scoped queue.
type MutationQueueFactory interface {
	Open(workspaceRoot string) (QueueStore, error)
}

// SignerResolver resolves the signing identity for queue and flush operations.
type SignerResolver interface {
	Resolve(context.Context, SignerOptions, bool) (nip34.Signer, bool, error)
}

// QueuedMutationTransport republishes an already-signed, already-wrapped queued
// request and interprets the correlated authoritative response.
//
// It exists as a seam because offline behaviour is only testable when the
// transport can be made to fail in the exact ways a disconnected or flaky relay
// fails: refuse everything, accept partially, time out, or answer twice.
type QueuedMutationTransport interface {
	ExchangeStored(context.Context, StoredExchangeRequest) (StoredExchangeResult, error)
}

// MutationMaterializationProbe reports whether the local read-only index proves
// an acknowledged mutation is visible in this workspace.
type MutationMaterializationProbe interface {
	Observe(context.Context, mutationqueue.Entry, string) (MaterializationEvidence, error)
}

// Dependencies contains process-external seams. Zero values select safe
// production defaults.
type Dependencies struct {
	StoreOpener          StoreOpener
	Clock                Clock
	MutationQueue        MutationQueueFactory
	SignerResolver       SignerResolver
	QueuedTransport      QueuedMutationTransport
	MaterializationProbe MutationMaterializationProbe
}

// Runtime is invocation-scoped. It owns no background goroutines and callers
// must not retain stores passed to callbacks.
type Runtime struct {
	storeOpener    StoreOpener
	clock          Clock
	queueFactory   MutationQueueFactory
	signers        SignerResolver
	queueTransport QueuedMutationTransport
	probe          MutationMaterializationProbe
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
	queueFactory := dependencies.MutationQueue
	if queueFactory == nil {
		queueFactory = durableQueueFactory{}
	}
	signers := dependencies.SignerResolver
	if signers == nil {
		signers = defaultSignerResolver{}
	}
	transport := dependencies.QueuedTransport
	if transport == nil {
		transport = relayStoredTransport{}
	}
	probe := dependencies.MaterializationProbe
	runtime := &Runtime{
		storeOpener: opener, clock: clock, queueFactory: queueFactory,
		signers: signers, queueTransport: transport,
	}
	if probe == nil {
		probe = indexedMaterializationProbe{runtime: runtime}
	}
	runtime.probe = probe
	return runtime
}

func (r *Runtime) Now() time.Time {
	if r == nil || r.clock == nil {
		return systemClock{}.Now()
	}
	return r.clock.Now()
}
