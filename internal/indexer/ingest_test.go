package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const testRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo"

type testAuthorizer struct {
	mu     sync.Mutex
	result AuthorizationResult
	err    error
}

func (a *testAuthorizer) set(result AuthorizationResult, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.result, a.err = result, err
}

func (a *testAuthorizer) decide() (AuthorizationResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.result, a.err
}

func (a *testAuthorizer) DecideOperation(context.Context, AuthorizedEvent, protocol.Operation) (AuthorizationResult, error) {
	return a.decide()
}
func (a *testAuthorizer) DecideCheckpoint(context.Context, AuthorizedEvent, protocol.TaskCheckpointV3) (AuthorizationResult, error) {
	return a.decide()
}
func (a *testAuthorizer) DecideMemoryOperation(context.Context, AuthorizedEvent, protocol.MemoryAppendPayload) (AuthorizationResult, error) {
	return a.decide()
}
func (a *testAuthorizer) DecideMemorySnapshot(context.Context, AuthorizedEvent, protocol.MemorySnapshotV1) (AuthorizationResult, error) {
	return a.decide()
}
func (a *testAuthorizer) DecideFormula(context.Context, AuthorizedEvent, protocol.FormulaV1) (AuthorizationResult, error) {
	return a.decide()
}
func (a *testAuthorizer) DecideMoleculeRun(context.Context, AuthorizedEvent, protocol.MoleculeRunV1) (AuthorizationResult, error) {
	return a.decide()
}

func allowAuthorization() AuthorizationResult {
	return AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}
}

func denyAuthorization() AuthorizationResult {
	return AuthorizationResult{
		Resolution: indexstore.AuthorizationDenied,
		Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny, Reason: "denied"},
		Reason:     "denied",
	}
}

func unresolvedTestAuthorization() AuthorizationResult {
	return AuthorizationResult{
		Resolution: indexstore.AuthorizationUnresolved,
		Decision:   materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved, Reason: "policy unavailable"},
		Reason:     "policy unavailable",
	}
}

func newTestIndexer(t *testing.T, authorization *testAuthorizer, relay RelaySource, mutate func(*Options)) (*Indexer, *indexsqlite.Store) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	options := Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"}}
	if mutate != nil {
		mutate(&options)
	}
	indexer, err := New(store, authorization, relay, options)
	if err != nil {
		t.Fatal(err)
	}
	return indexer, store
}

func signedOperation(t *testing.T, createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	rawValue, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: testRepository, TaskID: taskID,
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), Parents: append([]string(nil), parents...),
		Field: field, Value: rawValue,
	}
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainTask.Topic()},
			{protocol.TagOp, string(op)},
			{protocol.TagAddress, testRepository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	secret := [32]byte{1}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func signedLifecycle(t *testing.T, createdAt int64, taskID string, parent string) *gonostr.Event {
	t.Helper()
	return signedOperation(t, createdAt, taskID, protocol.OpLifecycleTransition, "", materializer.LifecycleTransitionPayload{
		Status: "open", StatusCategory: protocol.StatusUnstarted,
	}, parent)
}

func envelope(t *testing.T, event *gonostr.Event, relay string) SourceEnvelope {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return SourceEnvelope{
		Relay: relay, Event: event, Raw: raw, Encoding: indexstore.RawEncodingCanonicalNostrJSON,
		Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("test-filter")),
		ScanGeneration: "scan-test", ReceivedAt: time.Unix(1000, 0).UTC(),
	}
}

func TestVerifiedIngestionRejectsTrustBoundaryFailures(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)
	valid := signedOperation(t, 10, "task-verify", protocol.OpFieldSet, "title", "valid")

	forged := *valid
	forged.ID[0] ^= 0xff
	invalidSignature := *valid
	invalidSignature.Sig[0] ^= 0xff
	malformed := &gonostr.Event{CreatedAt: 10, Kind: gonostr.Kind(protocol.KindOperation), Content: `{"schema":"manifest.operation.v1"}`}
	secret := [32]byte{2}
	if err := malformed.Sign(secret); err != nil {
		t.Fatal(err)
	}
	unknown := &gonostr.Event{CreatedAt: 10, Kind: 1, Content: "unknown"}
	if err := unknown.Sign(secret); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		event  *gonostr.Event
		reason indexstore.ReasonCode
	}{
		{"forged-id", &forged, indexstore.ReasonInvalidEventID},
		{"invalid-signature", &invalidSignature, indexstore.ReasonInvalidSignature},
		{"malformed-protocol", malformed, indexstore.ReasonMalformedProtocol},
		{"unknown-kind", unknown, indexstore.ReasonUnsupportedKind},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := indexer.Ingest(context.Background(), envelope(t, test.event, "wss://relay.example"))
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != IngestRejected || result.Reason != test.reason {
				t.Fatalf("got status=%s reason=%s", result.Status, result.Reason)
			}
			if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
				_, found, err := tx.RejectedInput(context.Background(), result.RawDigest)
				if err == nil && !found {
					t.Errorf("rejected input was not persisted")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOversizedAndPresenceInputsDoNotEnterCorpus(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, _ := newTestIndexer(t, authorizer, nil, func(options *Options) { options.MaxRawBytes = 32 })
	event := signedOperation(t, 10, "task-large", protocol.OpFieldSet, "title", "large")
	result, err := indexer.Ingest(context.Background(), envelope(t, event, "wss://relay.example"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != indexstore.ReasonRawTooLarge {
		t.Fatalf("reason=%s", result.Reason)
	}

	presenceBody := protocol.Presence{Schema: protocol.SchemaPresenceV1, Op: protocol.PresenceViewing, Scope: testRepository, Target: "task-presence", ExpiresAt: 100}
	content, _ := json.Marshal(presenceBody)
	presence := &gonostr.Event{CreatedAt: 10, Kind: gonostr.Kind(protocol.KindPresence), Content: string(content), Tags: gonostr.Tags{
		{protocol.TagSchema, protocol.SchemaPresenceV1}, {protocol.TagTopic, "manifest:presence"},
		{protocol.TagOp, string(protocol.PresenceViewing)}, {protocol.TagAddress, testRepository},
	}}
	secret := [32]byte{3}
	if err := presence.Sign(secret); err != nil {
		t.Fatal(err)
	}
	presenceIndexer, presenceStore := newTestIndexer(t, authorizer, nil, nil)
	ignored, err := presenceIndexer.Ingest(context.Background(), envelope(t, presence, "wss://relay.example"))
	if err != nil {
		t.Fatal(err)
	}
	if ignored.Status != IngestIgnoredEphemeral {
		t.Fatalf("status=%s", ignored.Status)
	}
	if err := presenceStore.View(context.Background(), func(tx indexstore.ReadTx) error {
		_, found, err := tx.ValidEvent(context.Background(), presence.ID.Hex())
		if err == nil && found {
			t.Errorf("presence entered valid corpus")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizationOutcomesAndRetry(t *testing.T) {
	authorizer := &testAuthorizer{result: denyAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)
	denied := signedOperation(t, 10, "task-auth-deny", protocol.OpFieldSet, "title", "denied")
	result, err := indexer.Ingest(context.Background(), envelope(t, denied, "wss://relay.example"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Disposition != indexstore.DispositionRejectedAuthorization {
		t.Fatalf("disposition=%s", result.Disposition)
	}

	authorizer.set(unresolvedTestAuthorization(), errors.New("resolver offline"))
	pending := signedOperation(t, 11, "task-auth-retry", protocol.OpFieldSet, "title", "retry")
	result, err = indexer.Ingest(context.Background(), envelope(t, pending, "wss://relay.example"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestQuarantined {
		t.Fatalf("status=%s", result.Status)
	}
	authorizer.set(allowAuthorization(), nil)
	result, err = indexer.RetryAuthorization(context.Background(), pending.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestApplied {
		t.Fatalf("retry status=%s", result.Status)
	}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		evidence, err := tx.AuthorizationEvidence(context.Background(), pending.ID.Hex())
		if err != nil {
			return err
		}
		if len(evidence) != 2 || evidence[0].Resolution != indexstore.AuthorizationUnresolved || evidence[1].Resolution != indexstore.AuthorizationAllowed {
			t.Errorf("unexpected evidence: %#v", evidence)
		}
		_, quarantined, err := tx.Quarantine(context.Background(), pending.ID.Hex())
		if err == nil && quarantined {
			t.Errorf("quarantine was not cleared")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateMultiRelayAndPendingCascade(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()
	title := signedOperation(t, 10, "task-cascade", protocol.OpFieldSet, "title", "title")
	lifecycle := signedLifecycle(t, 20, "task-cascade", title.ID.Hex())
	missing := signedOperation(t, 30, "task-cascade", protocol.OpFieldSet, "description", "arrived", lifecycle.ID.Hex())
	child := signedOperation(t, 40, "task-cascade", protocol.OpFieldSet, "owner", "alice", missing.ID.Hex())
	for _, event := range []*gonostr.Event{title, lifecycle} {
		if result, err := indexer.Ingest(ctx, envelope(t, event, "wss://relay-a.example")); err != nil || result.Status != IngestApplied {
			t.Fatalf("seed ingest status=%s err=%v", result.Status, err)
		}
	}
	pending, err := indexer.Ingest(ctx, envelope(t, child, "wss://relay-a.example"))
	if err != nil {
		t.Fatal(err)
	}
	if pending.Status != IngestPendingParent {
		t.Fatalf("status=%s", pending.Status)
	}
	duplicate, err := indexer.Ingest(ctx, envelope(t, child, "wss://relay-b.example"))
	if err != nil {
		t.Fatal(err)
	}
	if duplicate.Status != IngestDuplicate {
		t.Fatalf("duplicate status=%s", duplicate.Status)
	}
	repaired, err := indexer.Ingest(ctx, envelope(t, missing, "wss://relay-a.example"))
	if err != nil {
		t.Fatal(err)
	}
	if len(repaired.ReleasedPendingIDs) != 1 || repaired.ReleasedPendingIDs[0] != child.ID.Hex() {
		t.Fatalf("released=%v", repaired.ReleasedPendingIDs)
	}
	key := indexstore.TaskKey{Repository: testRepository, TaskID: "task-cascade"}
	if pendingRows, err := indexer.Pending(ctx, key); err != nil || len(pendingRows) != 0 {
		t.Fatalf("pending=%v err=%v", pendingRows, err)
	}
	if _, found, err := indexer.Task(ctx, key); err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		replay, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: testRepository, Task: &key})
		if err != nil {
			return err
		}
		count := 0
		for _, input := range replay {
			if input.Event.EventID == child.ID.Hex() {
				count++
			}
		}
		if count != 1 {
			t.Errorf("child replay count=%d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
