package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
	corpus "github.com/chebizarro/nostrig/test/compat/beads"
)

// This file is the scenario-scoped part of the corpus adapter: the injected
// backend the `offline-queued` scenario runs against.
//
// The offline workflow cannot be certified with the generic hermetic fixture
// alone. It needs three things no committed manifest can carry: a signing
// identity (which must never appear in a manifest), a coordinator that can be
// disconnected and then reconnected, and local index evidence that appears only
// after the reconnect. All three are injected here, beside the command tree,
// and nothing in this file changes what bd does — it supplies the backend bd
// talks to and the evidence bd reads.

const (
	// offlineBackendEnv is a reserved, test-only environment action. It is
	// consumed and removed by this adapter before bd runs, so no bd invocation
	// ever observes it and production behavior is untouched.
	offlineBackendEnv = "BD_COMPAT_BACKEND"
	// offlineBackendConnected reconnects the injected coordinator, flushes the
	// queue through the shared service, and lands the converged evidence.
	offlineBackendConnected = "connected"

	// offlineScenario is the one scenario this backend serves.
	offlineScenario = "offline-queued"

	// The queued content is fixed here and in the manifest together: the
	// adapter must be able to derive the canonical identity of the task the
	// scenario creates offline, and a fixture cannot read it back out of a
	// signed request.
	offlineTaskTitle   = "Offline created task"
	offlineCommentBody = "queued while disconnected"
	offlineMemoryBody  = "queued memory written while disconnected"

	// offlineSignerSecret is a fixed local-development key. It signs nothing
	// that leaves the test process: every request it produces is stored in a
	// disposable workspace and replayed against the injected backend.
	offlineSignerSecret = "1111111111111111111111111111111111111111111111111111111111111111"
)

// activeOfflineBackend is set for the offline scenario only, so every other
// scenario keeps running against exactly the production seams.
var activeOfflineBackend *offlineQueueBackend

// offlineQueueBackend is a disconnectable coordinator plus the evidence probe
// that decides when a queued mutation is locally proven.
type offlineQueueBackend struct {
	mu        sync.Mutex
	connected bool
	signer    nip34.Signer
	pubkey    string
	// applied maps a queue ID to the revision the coordinator acknowledged.
	applied map[string]string
	// attempts counts publish attempts per queue ID, so a repeated flush is
	// visibly one republication rather than a second, different submission.
	attempts map[string]int
	// bytes records the exact stored request each attempt carried, so a flush
	// that rebuilt or re-signed anything fails loudly.
	bytes map[string]string
}

func newOfflineQueueBackend() (*offlineQueueBackend, error) {
	signer, err := nip34.NewPrivateKeySigner(offlineSignerSecret)
	if err != nil {
		return nil, err
	}
	secret, err := gonostr.SecretKeyFromHex(offlineSignerSecret)
	if err != nil {
		return nil, err
	}
	return &offlineQueueBackend{
		signer: signer, pubkey: secret.Public().Hex(),
		applied: map[string]string{}, attempts: map[string]int{}, bytes: map[string]string{},
	}, nil
}

// Resolve supplies the deterministic signing identity.
func (b *offlineQueueBackend) Resolve(context.Context, cliapp.SignerOptions, bool) (nip34.Signer, bool, error) {
	return b.signer, true, nil
}

// ExchangeStored is the coordinator boundary. While disconnected it refuses
// exactly as an unreachable relay set does: nothing is accepted, so nothing can
// be mistaken for authoritative.
func (b *offlineQueueBackend) ExchangeStored(_ context.Context, request cliapp.StoredExchangeRequest) (cliapp.StoredExchangeResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := request.Entry
	stored := string(entry.InnerEventJSON) + "|" + string(entry.GiftWrapEventJSON)
	if previous, seen := b.bytes[entry.QueueID]; seen && previous != stored {
		return cliapp.StoredExchangeResult{}, fmt.Errorf(
			"queued request %s was rebuilt between attempts; a flush must republish the stored bytes", entry.QueueID)
	}
	b.bytes[entry.QueueID] = stored
	b.attempts[entry.QueueID]++
	if !b.connected {
		return cliapp.StoredExchangeResult{}, fmt.Errorf("no relay accepted ContextVM gift wrap")
	}
	revision := offlineRevision(entry.QueueID)
	b.applied[entry.QueueID] = revision
	return cliapp.StoredExchangeResult{
		AcceptedRelays: 1, Acknowledged: true,
		ResponseEventID: offlineResponseID(entry.QueueID),
		Result:          offlineACK(entry, revision),
	}, nil
}

// Observe is the materialization probe. An acknowledgement alone never
// materializes an entry: the backend must have applied exactly the revision the
// acknowledgement named.
func (b *offlineQueueBackend) Observe(_ context.Context, entry mutationqueue.Entry, _ string) (cliapp.MaterializationEvidence, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry.ACK == nil {
		return cliapp.MaterializationEvidence{Reason: "the entry has no acknowledgement to prove"}, nil
	}
	applied, ok := b.applied[entry.QueueID]
	if !ok || applied != entry.ACK.Revision {
		return cliapp.MaterializationEvidence{Reason: "the acknowledged revision is not present locally"}, nil
	}
	return cliapp.MaterializationEvidence{
		Observed: true, Revision: applied, IndexKeys: entry.Resource.IndexKeys,
	}, nil
}

func (b *offlineQueueBackend) dependencies(base cliapp.Dependencies) cliapp.Dependencies {
	base.SignerResolver = b
	base.QueuedTransport = b
	base.MaterializationProbe = b
	return base
}

// offlineRevision derives the revision the coordinator would have produced. It
// is a valid event identifier so the real acknowledgement validation applies.
func offlineRevision(queueID string) string {
	sum := sha256.Sum256([]byte("manifest.compat.offline.revision|" + queueID))
	return hex.EncodeToString(sum[:])
}

func offlineResponseID(queueID string) string {
	sum := sha256.Sum256([]byte("manifest.compat.offline.response|" + queueID))
	return hex.EncodeToString(sum[:])
}

// offlineACK renders the acknowledgement payload the real methods return, so
// the product's own validation and revision extraction run unchanged.
func offlineACK(entry mutationqueue.Entry, revision string) json.RawMessage {
	if entry.Resource.Kind == string(taskfabric.MutationMemory) {
		body, _ := json.Marshal(map[string]any{
			"memory_id": entry.Resource.ResourceID, "key": "",
			"current_operation_id": revision, "snapshot_event_id": revision,
			"projection_digest": revision,
		})
		return body
	}
	body, _ := json.Marshal(map[string]any{
		"task_id": entry.Resource.ResourceID, "event_id": revision, "revision": revision,
	})
	return body
}

// takeBackendAction removes the reserved action from an invocation.
//
// It is removed rather than merely ignored so no bd process ever sees a BD_*
// variable: bd warns about those, and a warning on stderr would be part of the
// scenario's own contract.
func takeBackendAction(invocation corpus.Invocation) (corpus.Invocation, string) {
	action, present := invocation.Env[offlineBackendEnv]
	if !present {
		return invocation, ""
	}
	env := make(map[string]string, len(invocation.Env))
	for name, value := range invocation.Env {
		if name == offlineBackendEnv {
			continue
		}
		env[name] = value
	}
	invocation.Env = env
	return invocation, action
}

// applyBackendAction performs one backend transition.
//
// Reconnecting is deliberately more than flipping a flag: it flushes the queue
// through the shared service, requires every queued mutation to converge, and
// then lands the local evidence a converged read must see. A partial outcome
// aborts the scenario instead of being compared, because the workflow it was
// certifying did not happen.
func applyBackendAction(ctx context.Context, action, workspaceRoot string) error {
	backend := activeOfflineBackend
	if backend == nil {
		return fmt.Errorf("%s is only available to the %s scenario", offlineBackendEnv, offlineScenario)
	}
	if action != offlineBackendConnected {
		return fmt.Errorf("%s=%q is not a recognized backend action", offlineBackendEnv, action)
	}
	backend.mu.Lock()
	backend.connected = true
	backend.mu.Unlock()

	runtime := cliapp.NewRuntime(backend.dependencies(cliapp.Dependencies{Clock: mutationClock}))
	flush, err := runtime.FlushMutationQueue(ctx, cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: workspaceRoot,
		IndexPath:     filepath.Join(workspaceRoot, "index.db"),
		Relays:        []string{bdfixture.DefaultRelay},
		Timeout:       30 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("flush queued mutations: %w", err)
	}
	if flush.Attempted == 0 {
		return fmt.Errorf("the reconnect flushed nothing; the scenario queued no mutation")
	}
	if flush.Materialized != flush.Attempted {
		return fmt.Errorf("only %d of %d queued mutations converged: %+v",
			flush.Materialized, flush.Attempted, flush.Outcomes)
	}
	for queueID, attempts := range backend.attempts {
		if attempts != 1 {
			return fmt.Errorf("queued request %s was published %d times; a flush must submit it once", queueID, attempts)
		}
	}
	return landOfflineEvidence(ctx, workspaceRoot)
}

// landOfflineEvidence rebuilds the workspace index with the state the flushed
// mutations produced.
//
// The evidence is built by the shared fixture through the real indexer, so the
// converged read at the end of the scenario reads a projection the production
// pipeline produced rather than a value this adapter asserted.
func landOfflineEvidence(ctx context.Context, workspaceRoot string) error {
	indexPath := filepath.Join(workspaceRoot, "index.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(indexPath + suffix); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("clear index before landing evidence: %w", err)
		}
	}
	taskID, err := OfflineCreatedTaskID()
	if err != nil {
		return err
	}
	spec := corpus.CorpusSeedSpec(true)
	spec.Tasks = append(spec.Tasks, bdfixture.TaskSeed{
		ID: taskID, Title: offlineTaskTitle, Status: "open",
		Category: protocol.StatusUnstarted, Base: 700,
	})
	spec.Comments = append(spec.Comments, bdfixture.CommentSeed{
		TaskID: "task-alpha", Body: offlineCommentBody, CreatedAt: 620,
	})
	spec.Memories = append(spec.Memories, bdfixture.MemorySeed{
		Key: "offline-note", Title: "Offline note", Body: offlineMemoryBody, CreatedAt: 630,
	})
	fixture, err := bdfixture.Seed(ctx, indexPath, spec)
	if err != nil {
		return fmt.Errorf("land converged evidence: %w", err)
	}
	return fixture.RejectionError()
}

// OfflineCreatedTaskID derives the canonical ID the scenario's offline create
// mints. The manifest names the same ID in its converged read, so a change to
// minting fails the scenario instead of silently renaming a task.
func OfflineCreatedTaskID() (string, error) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return bdcompat.MintTaskID(bdfixture.DefaultRepository, offlineTaskTitle, "", at)
}

// offlineScenarioActive reports whether a scenario needs the injected backend.
func offlineScenarioActive(name string) bool { return strings.TrimSpace(name) == offlineScenario }
