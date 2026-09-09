package cliapp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const queueTestRepository = "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:fleet-planning"

// scriptedSigner is a deterministic local identity. Signing is real: the queue
// stores exactly the bytes a relay would have received.
type scriptedSigner struct {
	signer  *nip34.PrivateKeySigner
	pubkey  string
	calls   int
	failure error
}

func newScriptedSigner(t *testing.T) *scriptedSigner {
	t.Helper()
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatalf("build signer: %v", err)
	}
	return &scriptedSigner{signer: signer, pubkey: secret.Public().Hex()}
}

func (s *scriptedSigner) Resolve(context.Context, cliapp.SignerOptions, bool) (nip34.Signer, bool, error) {
	s.calls++
	if s.failure != nil {
		return nil, false, s.failure
	}
	return s.signer, true, nil
}

// refusingQueueFactory proves a code path never reached durable storage.
type refusingQueueFactory struct{ opens int }

func (f *refusingQueueFactory) Open(string) (cliapp.QueueStore, error) {
	f.opens++
	return nil, errors.New("the queue must not be opened on this path")
}

// scriptedTransport replays fixed authoritative outcomes and records the exact
// bytes each attempt would have published.
type scriptedTransport struct {
	mu        sync.Mutex
	results   []cliapp.StoredExchangeResult
	errors    []error
	innerSeen []string
	outerSeen []string
	calls     int
}

func (t *scriptedTransport) ExchangeStored(_ context.Context, request cliapp.StoredExchangeRequest) (cliapp.StoredExchangeResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	index := t.calls
	t.calls++
	t.innerSeen = append(t.innerSeen, string(request.Entry.InnerEventJSON))
	t.outerSeen = append(t.outerSeen, string(request.Entry.GiftWrapEventJSON))
	var result cliapp.StoredExchangeResult
	if index < len(t.results) {
		result = t.results[index]
	}
	var err error
	if index < len(t.errors) {
		err = t.errors[index]
	}
	return result, err
}

// scriptedProbe is the deterministic stand-in for the workspace index.
type scriptedProbe struct {
	evidence cliapp.MaterializationEvidence
	err      error
	calls    int
}

func (p *scriptedProbe) Observe(context.Context, mutationqueue.Entry, string) (cliapp.MaterializationEvidence, error) {
	p.calls++
	return p.evidence, p.err
}

func taskACK(revision string) json.RawMessage {
	return json.RawMessage(`{"task_id":"task-1","event_id":"` + revision + `","revision":"` + revision + `"}`)
}

func revisionHex(fill byte) string {
	return strings.Repeat(string(rune('a'+fill%6)), 64)
}

func updateEvent(t *testing.T, taskID, base string, at time.Time) *gonostr.Event {
	t.Helper()
	return buildQueueEvent(t, "task/update", map[string]any{
		"task_id": taskID, "base_event_id": base, "repo_addr": queueTestRepository,
		"description": "written while disconnected",
	}, at)
}

func buildQueueEvent(t *testing.T, method string, params map[string]any, at time.Time) *gonostr.Event {
	t.Helper()
	recipient := gonostr.Generate().Public().Hex()
	event, err := nip34.BuildContextVMCommand(method, recipient, params, at)
	if err != nil {
		t.Fatalf("build %s: %v", method, err)
	}
	return event
}

func queueRuntime(t *testing.T, signer *scriptedSigner, transport cliapp.QueuedMutationTransport,
	probe cliapp.MutationMaterializationProbe) *cliapp.Runtime {
	t.Helper()
	return cliapp.NewRuntime(cliapp.Dependencies{
		SignerResolver: signer, QueuedTransport: transport, MaterializationProbe: probe,
	})
}

func queueOne(t *testing.T, runtime *cliapp.Runtime, root string, event *gonostr.Event) mutationqueue.Entry {
	t.Helper()
	result, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
		Mutation:      cliapp.MutationRequest{CLIOperation: "task-update", Timeout: time.Second},
		WorkspaceRoot: root, Event: event,
	})
	if err != nil {
		t.Fatalf("queue mutation: %v", err)
	}
	return result.Entry
}

// An online-only operation must be refused before a signer is resolved or any
// queue file is touched: a refusal that first unlocked a key or created state
// would leak both.
func TestQueueEligibilityPrecedesSignerAndStorage(t *testing.T) {
	signer := newScriptedSigner(t)
	factory := &refusingQueueFactory{}
	runtime := cliapp.NewRuntime(cliapp.Dependencies{SignerResolver: signer, MutationQueue: factory})

	for _, testCase := range []struct {
		name   string
		method string
		params map[string]any
	}{
		{"claim", "task/claim", map[string]any{"task_id": "task-1", "base_event_id": revisionHex(0), "repo_addr": queueTestRepository}},
		{"close", "task/close", map[string]any{"task_id": "task-1", "base_event_id": revisionHex(0), "repo_addr": queueTestRepository}},
		{"status change", "task/update", map[string]any{"task_id": "task-1", "base_event_id": revisionHex(0), "repo_addr": queueTestRepository, "status": "closed"}},
		{"formula", "formula/publish", map[string]any{"repo_addr": queueTestRepository, "formula_event": map[string]any{}}},
		{"import", "beads/import-apply", map[string]any{"repo_addr": queueTestRepository}},
		{"display allocation", "task/create", map[string]any{"repo_addr": queueTestRepository, "task_id": "task-9", "title": "x", "allocate_display_id": true}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			event := buildQueueEvent(t, testCase.method, testCase.params, time.Unix(1_701_000_000, 0))
			_, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
				Mutation:      cliapp.MutationRequest{CLIOperation: "unused", Timeout: time.Second},
				WorkspaceRoot: t.TempDir(), Event: event,
			})
			if err == nil {
				t.Fatal("an online-only operation must not be queueable")
			}
			if cliapp.Classify(err) != cliapp.ErrorUsage {
				t.Fatalf("refusal kind = %s, want usage", cliapp.Classify(err))
			}
			if !errors.Is(err, taskfabric.ErrQueueIneligible) {
				t.Fatalf("refusal does not wrap the registry decision: %v", err)
			}
		})
	}
	if signer.calls != 0 {
		t.Fatalf("a refused queue request resolved a signer %d time(s)", signer.calls)
	}
	if factory.opens != 0 {
		t.Fatalf("a refused queue request opened the queue %d time(s)", factory.opens)
	}
}

// --queue means "do not contact a relay". Combining it with a mode that only
// makes sense online is a usage error, not a silent preference.
func TestQueueRefusesIncompatibleModes(t *testing.T) {
	signer := newScriptedSigner(t)
	factory := &refusingQueueFactory{}
	runtime := cliapp.NewRuntime(cliapp.Dependencies{SignerResolver: signer, MutationQueue: factory})
	event := updateEvent(t, "task-1", revisionHex(0), time.Unix(1_701_000_100, 0))

	for name, mutation := range map[string]cliapp.MutationRequest{
		"dry run": {CLIOperation: "task-update", DryRun: true, Timeout: time.Second},
		"no wait": {CLIOperation: "task-update", NoWait: true, Timeout: time.Second},
	} {
		_, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
			Mutation: mutation, WorkspaceRoot: t.TempDir(), Event: event,
		})
		if err == nil || cliapp.Classify(err) != cliapp.ErrorUsage {
			t.Errorf("%s with --queue = %v, want a usage error", name, err)
		}
	}
	if signer.calls != 0 || factory.opens != 0 {
		t.Fatal("an incompatible flag combination touched the signer or the queue")
	}
}

// A workspace is required: the queue is workspace state, so queueing outside
// one would scatter signed intents in arbitrary directories.
func TestQueueRequiresAWorkspace(t *testing.T) {
	runtime := queueRuntime(t, newScriptedSigner(t), &scriptedTransport{}, &scriptedProbe{})
	_, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
		Mutation: cliapp.MutationRequest{CLIOperation: "task-update", Timeout: time.Second},
		Event:    updateEvent(t, "task-1", revisionHex(0), time.Unix(1_701_000_200, 0)),
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("queueing without a workspace = %v, want a usage error", err)
	}
}

// The committed entry records the revision it was built on, which is what makes
// a later conflict explainable and a rebase possible.
func TestQueueMutationCommitsPendingEntryWithItsCausalParent(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	runtime := queueRuntime(t, signer, &scriptedTransport{}, &scriptedProbe{})
	base := revisionHex(1)
	event := updateEvent(t, "task-1", base, time.Unix(1_701_000_300, 0))

	result, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
		Mutation:      cliapp.MutationRequest{CLIOperation: "task-update", Timeout: time.Second},
		WorkspaceRoot: root, Event: event,
	})
	if err != nil {
		t.Fatalf("queue mutation: %v", err)
	}
	if !result.MutationResult.Queued || result.MutationResult.QueueID != result.Entry.QueueID {
		t.Fatalf("queued result = %+v", result.MutationResult)
	}
	if result.MutationResult.QueueState != string(mutationqueue.StatePending) {
		t.Fatalf("queue state = %s", result.MutationResult.QueueState)
	}
	if result.Entry.OriginalBaseEventID != base {
		t.Fatalf("causal parent = %q, want %q", result.Entry.OriginalBaseEventID, base)
	}
	if result.Entry.SignerPubKey != signer.pubkey {
		t.Fatalf("entry signer = %q, want %q", result.Entry.SignerPubKey, signer.pubkey)
	}
	// The stored rumor is the built request with the signer's public key filled
	// in by NIP-59, so its identifier differs from the unsigned draft while its
	// ContextVM body must be identical.
	var stored gonostr.Event
	if err := json.Unmarshal(result.Entry.InnerEventJSON, &stored); err != nil {
		t.Fatalf("decode stored request: %v", err)
	}
	if stored.Content != event.Content {
		t.Fatal("the queued request is not the request that was built")
	}
	if stored.ID.Hex() != result.Entry.QueueID || result.Entry.RequestEventID != result.Entry.QueueID {
		t.Fatal("the queue id is not the stored request event id")
	}
	if result.Entry.Repository != queueTestRepository {
		t.Fatalf("entry repository = %q", result.Entry.Repository)
	}

	pending, err := runtime.PendingMutationQueue(context.Background(), root)
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 1 || pending[0].QueueID != result.Entry.QueueID {
		t.Fatalf("pending queue = %+v", pending)
	}
}

// Queue-on-offline queues only what provably never reached a relay.
func TestQueueWhenOfflineQueuesOnlyProvenFailures(t *testing.T) {
	t.Setenv("NOSTR_RELAY", "")
	t.Setenv("NOSTR_RELAYS", "")
	root := t.TempDir()
	runtime := queueRuntime(t, newScriptedSigner(t), &scriptedTransport{}, &scriptedProbe{})
	event := updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_000_400, 0))

	result, err := runtime.ExecuteOrQueueMutation(context.Background(),
		cliapp.MutationRequest{CLIOperation: "task-update", Timeout: time.Second},
		event, cliapp.QueueWhenOffline, cliapp.QueueContext{WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("offline fallback: %v", err)
	}
	if !result.MutationResult.Queued {
		t.Fatal("a mutation with no configured relay must be queued")
	}

	// An online-only operation still refuses deterministically rather than
	// publishing and then discovering it cannot fall back.
	claim := buildQueueEvent(t, "task/claim", map[string]any{
		"task_id": "task-1", "base_event_id": revisionHex(2), "repo_addr": queueTestRepository,
	}, time.Unix(1_701_000_500, 0))
	if _, err := runtime.ExecuteOrQueueMutation(context.Background(),
		cliapp.MutationRequest{CLIOperation: "task-claim", Timeout: time.Second},
		claim, cliapp.QueueWhenOffline, cliapp.QueueContext{WorkspaceRoot: root}); err == nil || cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("offline claim = %v, want a usage refusal", err)
	}
}

// The acceptance path: a disconnected queue, then a flush that republishes the
// same signed request, records its acknowledgement, and only materializes once
// the local index proves the acknowledged revision.
func TestFlushMaterializesOnlyWithQualifiedEvidence(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	revision := revisionHex(3)
	transport := &scriptedTransport{
		results: []cliapp.StoredExchangeResult{
			{AcceptedRelays: 2, Acknowledged: true, ResponseEventID: revisionHex(4), Result: taskACK(revision)},
			{AcceptedRelays: 2, Acknowledged: true, ResponseEventID: revisionHex(4), Result: taskACK(revision)},
		},
	}
	probe := &scriptedProbe{evidence: cliapp.MaterializationEvidence{Reason: "projection has not caught up"}}
	runtime := queueRuntime(t, signer, transport, probe)
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_001_000, 0)))

	request := cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}
	flush, err := runtime.FlushMutationQueue(context.Background(), request)
	if err == nil || cliapp.Classify(err) != cliapp.ErrorIncomplete {
		t.Fatalf("unproven flush = %v, want an incomplete outcome", err)
	}
	if flush.Materialized != 0 || flush.Published != 1 {
		t.Fatalf("unproven flush counters = %+v", flush)
	}
	status, err := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status[0].State != mutationqueue.StatePublished || status[0].ACK == nil {
		t.Fatalf("acknowledged entry = %s ack=%v", status[0].State, status[0].ACK)
	}

	// The index catches up; a second flush republishes the identical bytes and
	// now advances to the terminal state.
	probe.evidence = cliapp.MaterializationEvidence{Observed: true, Revision: revision}
	flush, err = runtime.FlushMutationQueue(context.Background(), request)
	if err != nil {
		t.Fatalf("proven flush: %v", err)
	}
	if flush.Materialized != 1 {
		t.Fatalf("proven flush counters = %+v", flush)
	}
	if transport.calls != 2 {
		t.Fatalf("transport calls = %d, want 2", transport.calls)
	}
	if transport.innerSeen[0] != transport.innerSeen[1] || transport.outerSeen[0] != transport.outerSeen[1] {
		t.Fatal("a repeated flush did not republish the exact stored bytes")
	}
	final, err := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if err != nil {
		t.Fatalf("final status: %v", err)
	}
	if final[0].State != mutationqueue.StateMaterialized {
		t.Fatalf("final state = %s", final[0].State)
	}
}

// A stale base revision is an authoritative conflict. The entry freezes, and a
// second flush refuses rather than silently republishing a request that can
// only fail the same way.
func TestFlushConflictFreezesEntryAndRefusesSilentRetry(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, ResponseEventID: revisionHex(5),
		Error: "stale_revision: task base_event_id conflict", ErrorCode: taskfabric.ConflictErrorCode,
	}}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_002_000, 0)))
	request := cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}

	flush, err := runtime.FlushMutationQueue(context.Background(), request)
	if err == nil || cliapp.Classify(err) != cliapp.ErrorConflict {
		t.Fatalf("conflicted flush = %v, want a conflict outcome", err)
	}
	if flush.Conflicted != 1 {
		t.Fatalf("conflict counters = %+v", flush)
	}
	status, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if status[0].State != mutationqueue.StateConflicted || status[0].LastError == nil {
		t.Fatalf("conflicted entry = %s error=%v", status[0].State, status[0].LastError)
	}

	// A blanket flush must not pick the frozen entry back up.
	repeat, err := runtime.FlushMutationQueue(context.Background(), request)
	if err != nil || repeat.Attempted != 0 {
		t.Fatalf("a frozen entry was retried: attempted=%d err=%v", repeat.Attempted, err)
	}
	// Naming it explicitly is a usage error that points at rebase.
	named := request
	named.QueueIDs = []string{entry.QueueID}
	if _, err := runtime.FlushMutationQueue(context.Background(), named); err == nil ||
		cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("explicit flush of a conflicted entry = %v, want a usage refusal", err)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want exactly one publication", transport.calls)
	}
}

func TestQueueFlushConflictDetailsRoundTripThroughErrorWire(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{
		{
			AcceptedRelays: 1, Acknowledged: true, ResponseEventID: revisionHex(5),
			Error: "stale_revision: task-1 base_event_id conflict", ErrorCode: taskfabric.ConflictErrorCode,
		},
		{
			AcceptedRelays: 1, Acknowledged: true, ResponseEventID: revisionHex(6),
			Error: "active_claim: task-2 is already claimed", ErrorCode: taskfabric.ConflictErrorCode,
		},
	}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	first := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_002_100, 0)))
	second := queueOne(t, runtime, root, updateEvent(t, "task-2", revisionHex(3), time.Unix(1_701_002_200, 0)))

	flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorConflict || flush.Conflicted != 2 {
		t.Fatalf("conflicted flush = %+v err=%v, want two conflicts", flush, err)
	}
	_, code, _, _, _ := cliapp.ErrorMetadata(err)
	if code != string(cliapp.ReasonQueueFlushConflicted) {
		t.Fatalf("code = %q, want %q", code, cliapp.ReasonQueueFlushConflicted)
	}

	wire, marshalErr := json.Marshal(bdcompat.NewErrorEnvelope("queue flush", err))
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var roundTrip struct {
		Error struct {
			Code            string                      `json:"code"`
			ConflictDetails []cliapp.QueueEntryConflict `json:"conflict_details"`
		} `json:"error"`
	}
	if unmarshalErr := json.Unmarshal(wire, &roundTrip); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if roundTrip.Error.Code != string(cliapp.ReasonQueueFlushConflicted) {
		t.Fatalf("wire code = %q, want %q", roundTrip.Error.Code, cliapp.ReasonQueueFlushConflicted)
	}
	if len(roundTrip.Error.ConflictDetails) != 2 {
		t.Fatalf("wire conflict_details = %#v, want two entries", roundTrip.Error.ConflictDetails)
	}
	got := make(map[string]string, len(roundTrip.Error.ConflictDetails))
	for _, detail := range roundTrip.Error.ConflictDetails {
		got[detail.EntryID] = detail.Reason
	}
	if got[first.QueueID] != "stale_revision: task-1 base_event_id conflict" ||
		got[second.QueueID] != "active_claim: task-2 is already claimed" {
		t.Fatalf("wire conflict_details = %#v", roundTrip.Error.ConflictDetails)
	}
}

func TestFlushRejectionFreezesEntry(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "policy refused this mutation",
	}}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_003_000, 0)))

	flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorRejected {
		t.Fatalf("rejected flush = %v, want a rejection outcome", err)
	}
	if flush.Rejected != 1 {
		t.Fatalf("rejection counters = %+v", flush)
	}
	status, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if status[0].State != mutationqueue.StateRejected {
		t.Fatalf("rejected entry = %s", status[0].State)
	}
}

// A partial or unanswered publication is ambiguous: the entry advances out of
// pending so nothing republishes it blindly, and the operator is told.
func TestFlushAmbiguousPublicationIsReportedNotRetried(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{
		results: []cliapp.StoredExchangeResult{{AcceptedRelays: 1, Ambiguous: true}},
		errors:  []error{cliapp.Timeout("queue_flush_timeout", context.DeadlineExceeded)},
	}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_004_000, 0)))

	flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorTimeout {
		t.Fatalf("ambiguous flush = %v, want a timeout outcome", err)
	}
	if flush.Failed != 1 || !flush.Outcomes[0].Ambiguous {
		t.Fatalf("ambiguity was not reported: %+v", flush)
	}
	status, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if status[0].State != mutationqueue.StatePublished {
		t.Fatalf("ambiguous entry = %s, want published", status[0].State)
	}
}

// A malformed acknowledgement proves nothing, so the entry stays retryable
// instead of being frozen or falsely materialized.
func TestFlushMalformedAcknowledgementKeepsTheEntryRetryable(t *testing.T) {
	root := t.TempDir()
	probe := &scriptedProbe{evidence: cliapp.MaterializationEvidence{Observed: true}}
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Result: json.RawMessage(`{"task_id":"task-1"}`),
	}}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, probe)
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_005_000, 0)))

	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("a malformed acknowledgement must not report success")
	}
	if probe.calls != 0 {
		t.Fatal("a malformed acknowledgement must never reach the materialization probe")
	}
	status, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if status[0].State == mutationqueue.StateMaterialized || status[0].ACK != nil {
		t.Fatalf("a malformed acknowledgement was recorded: %s ack=%v", status[0].State, status[0].ACK)
	}
}

// Republishing an identical request must be safe: the coordinator answers the
// same acknowledgement, and the local record converges rather than duplicating.
func TestFlushDuplicateAcknowledgementConverges(t *testing.T) {
	root := t.TempDir()
	revision := revisionHex(3)
	ack := cliapp.StoredExchangeResult{AcceptedRelays: 1, Acknowledged: true, Result: taskACK(revision)}
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{ack, ack}}
	probe := &scriptedProbe{evidence: cliapp.MaterializationEvidence{Reason: "not yet indexed"}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, probe)
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_006_000, 0)))
	request := cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}

	for attempt := 0; attempt < 2; attempt++ {
		if _, err := runtime.FlushMutationQueue(context.Background(), request); err == nil {
			t.Fatalf("attempt %d: an unproven flush must report incompleteness", attempt)
		}
	}
	status, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if status[0].State != mutationqueue.StatePublished {
		t.Fatalf("duplicate acknowledgement state = %s", status[0].State)
	}
	if len(status[0].Attempts) != 2 {
		t.Fatalf("attempt history = %d entries, want 2", len(status[0].Attempts))
	}
}

// Publishing a request signed by another identity would submit a command the
// current operator never authorized.
func TestFlushRefusesAMismatchedSigner(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{}
	original := newScriptedSigner(t)
	runtime := queueRuntime(t, original, transport, &scriptedProbe{})
	queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_007_000, 0)))

	other := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	flush, err := other.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	})
	if err == nil {
		t.Fatal("flushing with a different identity must fail")
	}
	if transport.calls != 0 {
		t.Fatal("a signer mismatch must be caught before publication")
	}
	if flush.Outcomes[0].Code != "queue_signer_mismatch" {
		t.Fatalf("outcome code = %q", flush.Outcomes[0].Code)
	}
}

// A rebase re-signs the same intent against a newer revision and leaves the
// original entry intact and linked.
func TestRebaseReplacesOnlyTheBaseRevision(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "stale_revision", ErrorCode: taskfabric.ConflictErrorCode,
	}}}
	runtime := queueRuntime(t, signer, transport, &scriptedProbe{})
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_008_000, 0)))
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected the conflict to be reported")
	}

	next := revisionHex(4)
	result, err := runtime.RebaseQueuedMutation(context.Background(), cliapp.RebaseQueuedMutationRequest{
		WorkspaceRoot: root, QueueID: entry.QueueID, BaseEventID: next, Now: time.Unix(1_701_008_100, 0),
	})
	if err != nil {
		t.Fatalf("rebase: %v", err)
	}
	if result.Entry.OriginalBaseEventID != next {
		t.Fatalf("replacement base = %q, want %q", result.Entry.OriginalBaseEventID, next)
	}
	if len(result.Entry.Rebases) != 1 || result.Entry.Rebases[0] != entry.QueueID {
		t.Fatalf("replacement lineage = %v", result.Entry.Rebases)
	}
	if result.Entry.State != mutationqueue.StatePending {
		t.Fatalf("replacement state = %s", result.Entry.State)
	}
	if result.Entry.CLIOperation != entry.CLIOperation || result.Entry.Repository != entry.Repository {
		t.Fatal("a rebase must not change the operation or its repository")
	}
	previous, _ := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if previous[0].SupersededBy != result.Entry.QueueID || previous[0].State != mutationqueue.StateConflicted {
		t.Fatalf("original entry = %+v", previous[0])
	}
	if string(previous[0].InnerEventJSON) == string(result.Entry.InnerEventJSON) {
		t.Fatal("a rebase must produce a newly signed request")
	}
}

// Creates and memory writes carry no revision, so a rebase would have nothing
// legitimate to change.
func TestRebaseIsUnsupportedWithoutARevision(t *testing.T) {
	root := t.TempDir()
	signer := newScriptedSigner(t)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "policy refused",
	}}}
	runtime := queueRuntime(t, signer, transport, &scriptedProbe{})
	create := buildQueueEvent(t, "task/create", map[string]any{
		"repo_addr": queueTestRepository, "task_id": "task-2", "title": "offline task",
	}, time.Unix(1_701_009_000, 0))
	result, err := runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
		Mutation:      cliapp.MutationRequest{CLIOperation: "task-create", Timeout: time.Second},
		WorkspaceRoot: root, Event: create,
	})
	if err != nil {
		t.Fatalf("queue create: %v", err)
	}
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected the rejection to be reported")
	}
	_, err = runtime.RebaseQueuedMutation(context.Background(), cliapp.RebaseQueuedMutationRequest{
		WorkspaceRoot: root, QueueID: result.Entry.QueueID, BaseEventID: revisionHex(4),
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Fatalf("rebasing a create = %v, want a usage refusal", err)
	}
	if !strings.Contains(err.Error(), "no task revision") {
		t.Fatalf("refusal message = %v", err)
	}
}

// Reconciliation advances a published entry once the index catches up, without
// republishing anything.
func TestReconcileAdvancesOnDelayedEvidence(t *testing.T) {
	root := t.TempDir()
	revision := revisionHex(3)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Result: taskACK(revision),
	}}}
	probe := &scriptedProbe{evidence: cliapp.MaterializationEvidence{Reason: "not yet indexed"}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, probe)
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_010_000, 0)))
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected an unproven flush")
	}

	if _, err := runtime.ReconcileQueuedMutation(context.Background(), root, "index.db", entry.QueueID); err == nil {
		t.Fatal("reconciling before the index catches up must report incompleteness")
	}
	probe.evidence = cliapp.MaterializationEvidence{Observed: true, Revision: revision}
	reconciled, err := runtime.ReconcileQueuedMutation(context.Background(), root, "index.db", entry.QueueID)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reconciled.State != mutationqueue.StateMaterialized {
		t.Fatalf("reconciled state = %s", reconciled.State)
	}
	if transport.calls != 1 {
		t.Fatalf("reconciliation republished %d time(s)", transport.calls-1)
	}
}

// Inspection is for diagnosing delivery, not for reading back signed commands.
func TestQueuedViewsAreRedacted(t *testing.T) {
	root := t.TempDir()
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Result: taskACK(revisionHex(3)),
	}}}
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	entry := queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_011_000, 0)))
	if _, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, Relays: []string{"wss://relay.example"}, Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected an unproven flush")
	}
	status, err := runtime.MutationQueueStatus(context.Background(), root, entry.QueueID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	encoded, err := json.Marshal(cliapp.ViewQueuedMutations(status))
	if err != nil {
		t.Fatalf("encode views: %v", err)
	}
	rendered := string(encoded)
	for _, forbidden := range []string{
		"inner_event", "gift_wrap", "\"content\"", "\"sig\"", "written while disconnected",
		"wss://", "nsec", status[0].SignerPubKey,
	} {
		if strings.Contains(rendered, forbidden) {
			t.Fatalf("redacted view leaked %q: %s", forbidden, rendered)
		}
	}
}

func TestAggregateFlushErrorsCarryPerEntryDetails(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		root := t.TempDir()
		transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{
			{AcceptedRelays: 1, Acknowledged: true, Error: "pid: task-1 is not yours"},
			{AcceptedRelays: 1, Acknowledged: true, Error: "pid: task-2: scope refused"},
		}}
		runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
		queueOne(t, runtime, root, updateEvent(t, "task-1", revisionHex(2), time.Unix(1_701_002_100, 0)))
		queueOne(t, runtime, root, updateEvent(t, "task-2", revisionHex(3), time.Unix(1_701_002_200, 0)))
		flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
			WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
		})
		if err == nil || cliapp.Classify(err) != cliapp.ErrorRejected || flush.Rejected != 2 {
			t.Fatalf("rejected flush = %+v err=%v, want two rejections", flush, err)
		}
		details := cliapp.ErrorConflictDetails(err)
		if len(details) != 2 {
			t.Fatalf("rejected conflict_details = %d entries, want 2", len(details))
		}
	})

	t.Run("failed", func(t *testing.T) {
		root := t.TempDir()
		transport := &scriptedTransport{
			errors: []error{
				errors.New("network unreachable"),
				errors.New("connection refused"),
			},
		}
		runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
		queueOne(t, runtime, root, updateEvent(t, "task-3", revisionHex(2), time.Unix(1_701_003_100, 0)))
		queueOne(t, runtime, root, updateEvent(t, "task-4", revisionHex(3), time.Unix(1_701_003_200, 0)))
		flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
			WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
		})
		if err == nil || cliapp.Classify(err) != cliapp.ErrorTimeout || flush.Failed != 2 {
			t.Fatalf("failed flush = %+v err=%v, want two failures", flush, err)
		}
		details := cliapp.ErrorConflictDetails(err)
		if len(details) != 2 {
			t.Fatalf("failed conflict_details = %d entries, want 2", len(details))
		}
	})

	t.Run("unproven", func(t *testing.T) {
		root := t.TempDir()
		transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{
			{AcceptedRelays: 1, Acknowledged: true, Result: taskACK(revisionHex(5))},
			{AcceptedRelays: 1, Acknowledged: true, Result: taskACK(revisionHex(6))},
		}}
		runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
		queueOne(t, runtime, root, updateEvent(t, "task-5", revisionHex(2), time.Unix(1_701_004_100, 0)))
		queueOne(t, runtime, root, updateEvent(t, "task-6", revisionHex(3), time.Unix(1_701_004_200, 0)))
		flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
			WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
		})
		if err == nil || cliapp.Classify(err) != cliapp.ErrorIncomplete || flush.Published != 2 {
			t.Fatalf("unproven flush = %+v err=%v, want two published", flush, err)
		}
		details := cliapp.ErrorConflictDetails(err)
		if len(details) != 2 {
			t.Fatalf("unproven conflict_details = %d entries, want 2", len(details))
		}
	})
}
func TestStoredExchangeThreadsCoordinatorErrorData(t *testing.T) {
	structured := json.RawMessage(`{"reason":"revision_mismatch"}`)
	transport := &scriptedTransport{results: []cliapp.StoredExchangeResult{{
		AcceptedRelays: 1, Acknowledged: true, Error: "the coordinator rejected the update",
		ErrorData: structured,
	}}}
	root := t.TempDir()
	runtime := queueRuntime(t, newScriptedSigner(t), transport, &scriptedProbe{})
	queueOne(t, runtime, root, updateEvent(t, "task-7", revisionHex(2), time.Unix(1_701_005_000, 0)))

	flush, err := runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: root, IndexPath: "index.db", Relays: []string{"wss://relay.invalid"}, Timeout: time.Second,
	})
	if err == nil || cliapp.Classify(err) != cliapp.ErrorConflict || flush.Conflicted != 1 {
		t.Fatalf("conflicted flush = %+v err=%v, want one conflict", flush, err)
	}
	details := cliapp.ErrorConflictDetails(err)
	if len(details) != 1 {
		t.Fatalf("conflict_details = %d entries, want 1", len(details))
	}
	if details[0].Reason == "" {
		t.Fatal("per-entry reason must not be emty")
	}
}
