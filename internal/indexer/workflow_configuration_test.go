package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// workflowAuthorizer allows every workflow entity. Signer authority is proven
// in internal/coordination; this file exercises projection, not policy.
type workflowAuthorizer struct{ teamPolicyAuthorizer }

func (a *workflowAuthorizer) DecideWorkflowConfiguration(context.Context, AuthorizedEvent, protocol.WorkflowConfigurationV1) (AuthorizationResult, error) {
	return a.decide()
}

type workflowScenario struct {
	owner       gonostr.SecretKey
	ownerPub    string
	repository  string
	policy      string
	policyEvent string
	at          time.Time
}

func newWorkflowScenario(t *testing.T) *workflowScenario {
	t.Helper()
	var owner gonostr.SecretKey
	owner[31] = 11
	s := &workflowScenario{owner: owner, ownerPub: owner.Public().Hex(), policyEvent: hexKey(0xc0), at: time.Unix(1_700_000_000, 0).UTC()}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	return s
}

func (s *workflowScenario) configuration(previous string, states ...protocol.WorkflowStateDefinition) protocol.WorkflowConfigurationV1 {
	if len(states) == 0 {
		states = []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		}
	}
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		InitialStateID: "backlog", States: states,
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
	}
}

func (s *workflowScenario) event(t *testing.T, configuration protocol.WorkflowConfigurationV1, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildWorkflowConfigurationEntityEvent(configuration, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

func newWorkflowIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &workflowAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

func workflowCurrent(t *testing.T, idx *Indexer, repository, scope string) (indexstore.WorkflowConfigurationRecord, bool) {
	t.Helper()
	record, found, err := idx.WorkflowConfiguration(context.Background(), indexstore.WorkflowConfigurationKey{Repository: repository, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

// TestWorkflowRevisionsProjectDeterministically proves the current projection is
// the lineage winner and that every revision stays retrievable by event ID.
func TestWorkflowRevisionsProjectDeterministically(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowScenario(t)
	idx, _ := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.configuration(""), s.at)
	second := s.event(t, s.configuration(first.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "done", Name: "Done", Category: protocol.StatusCompleted},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusStarted},
	), s.at.Add(time.Minute))
	ingestAll(t, idx, []*gonostr.Event{first, second})

	current, found := workflowCurrent(t, idx, s.repository, s.repository)
	if !found || current.EventID != second.ID.Hex() || current.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("current=%#v found=%t", current, found)
	}
	if len(current.Configuration.States) != 3 {
		t.Fatalf("current configuration = %#v", current.Configuration)
	}
	revision, found, err := idx.WorkflowConfigurationRevision(ctx, s.repository, first.ID.Hex())
	if err != nil || !found || revision.EventID != first.ID.Hex() {
		t.Fatalf("retained revision=%#v found=%t err=%v", revision, found, err)
	}

	// Re-ingesting the identical event changes nothing.
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: second})
	if err != nil || result.Status != IngestDuplicate {
		t.Fatalf("duplicate ingest status=%q err=%v", result.Status, err)
	}
}

// TestWorkflowRevisionWaitsForItsPredecessor proves an out-of-order successor is
// retained and pending rather than installed, and that the predecessor's later
// arrival releases it without a special replay path.
func TestWorkflowRevisionWaitsForItsPredecessor(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowScenario(t)
	idx, _ := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.configuration(""), s.at)
	second := s.event(t, s.configuration(first.ID.Hex()), s.at.Add(time.Minute))

	result, err := idx.Ingest(ctx, SourceEnvelope{Event: second})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestQuarantined || result.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("orphan successor status=%q reason=%q", result.Status, result.Reason)
	}
	if _, found := workflowCurrent(t, idx, s.repository, s.repository); found {
		t.Fatal("a successor whose predecessor is unknown must not govern")
	}

	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: first}); err != nil {
		t.Fatal(err)
	}
	current, found := workflowCurrent(t, idx, s.repository, s.repository)
	if !found || current.EventID != second.ID.Hex() || current.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("after predecessor arrival current=%#v found=%t", current, found)
	}
}

// TestWorkflowConcurrentSiblingsPickOneDeterministicWinner proves two revisions
// extending the same predecessor converge, and that the loser is retained.
func TestWorkflowConcurrentSiblingsPickOneDeterministicWinner(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowScenario(t)
	idx, _ := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	root := s.event(t, s.configuration(""), s.at)
	siblingA := s.event(t, s.configuration(root.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "review", Name: "Review", Category: protocol.StatusStarted},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusStarted},
	), s.at.Add(time.Minute))
	siblingB := s.event(t, s.configuration(root.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "shipped", Name: "Shipped", Category: protocol.StatusCompleted},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusStarted},
	), s.at.Add(time.Minute))
	ingestAll(t, idx, []*gonostr.Event{root, siblingA, siblingB})

	// NIP-01 replaceable tie-break on an equal created_at: the LOWEST event ID
	// wins (see replaceableEntityWins / TestReplaceableEntityWinsNIP01TieBreak).
	expected := siblingA.ID.Hex()
	if siblingB.ID.Hex() < expected {
		expected = siblingB.ID.Hex()
	}
	current, found := workflowCurrent(t, idx, s.repository, s.repository)
	if !found || current.EventID != expected {
		t.Fatalf("current=%s want deterministic winner %s", current.EventID, expected)
	}
	for _, sibling := range []*gonostr.Event{siblingA, siblingB} {
		if _, found, err := idx.WorkflowConfigurationRevision(ctx, s.repository, sibling.ID.Hex()); err != nil || !found {
			t.Fatalf("losing branch %s must stay retained: found=%t err=%v", sibling.ID.Hex(), found, err)
		}
	}
}

// TestWorkflowSuccessionViolationIsRejected proves a revision that would restate
// settled task data never governs, whatever its timestamp.
func TestWorkflowSuccessionViolationIsRejected(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowScenario(t)
	idx, _ := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.configuration(""), s.at)
	recategorized := s.event(t, s.configuration(first.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusCanceled},
	), s.at.Add(time.Minute))
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: first}); err != nil {
		t.Fatal(err)
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: recategorized})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonWorkflowSuccessionInvalid {
		t.Fatalf("status=%q reason=%q", result.Status, result.Reason)
	}
	current, _ := workflowCurrent(t, idx, s.repository, s.repository)
	if current.EventID != first.ID.Hex() {
		t.Fatalf("a refused successor must not govern: current=%s", current.EventID)
	}
}

// TestWorkflowLiveAndRebuiltProjectionsAgree is the item acceptance criterion:
// ingesting the same authorized revisions in any order, and rebuilding from the
// retained inputs, reach the same current revision and projection digest, while
// every revision stays individually retrievable.
func TestWorkflowLiveAndRebuiltProjectionsAgree(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowScenario(t)
	first := s.event(t, s.configuration(""), s.at)
	second := s.event(t, s.configuration(first.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "done", Name: "Done", Category: protocol.StatusCompleted},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusStarted},
	), s.at.Add(time.Minute))
	third := s.event(t, s.configuration(second.ID.Hex(),
		protocol.WorkflowStateDefinition{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		protocol.WorkflowStateDefinition{ID: "done", Name: "Done", Category: protocol.StatusCompleted},
		protocol.WorkflowStateDefinition{ID: "started", Name: "Started", Category: protocol.StatusStarted, Disabled: true},
	), s.at.Add(2*time.Minute))
	events := []*gonostr.Event{first, second, third}

	fingerprints := map[string]string{}
	for index, order := range permuteEvents(events) {
		idx, store := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "index.db"))
		ingestAll(t, idx, order)
		live := workflowFingerprint(t, store, s.repository)

		result, err := idx.RebuildRepository(ctx, s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil || !result.Activated {
			t.Fatalf("rebuild: result=%#v err=%v", result, err)
		}
		rebuilt := workflowFingerprint(t, store, s.repository)
		if live != rebuilt {
			t.Fatalf("permutation %d: live=%s rebuilt=%s", index, live, rebuilt)
		}
		current, found := workflowCurrent(t, idx, s.repository, s.repository)
		if !found || current.EventID != third.ID.Hex() {
			t.Fatalf("permutation %d current=%#v found=%t", index, current, found)
		}
		for _, event := range events {
			if _, found, err := idx.WorkflowConfigurationRevision(ctx, s.repository, event.ID.Hex()); err != nil || !found {
				t.Fatalf("permutation %d lost revision %s after rebuild: found=%t err=%v", index, event.ID.Hex(), found, err)
			}
		}
		fingerprints[live] = ""
	}
	if len(fingerprints) != 1 {
		t.Fatalf("arrival order changed the projection: %v", fingerprints)
	}
}

func workflowFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var records []indexstore.WorkflowConfigurationRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		records, err = tx.ListWorkflowConfigurations(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: repository})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	digests := make([]string, 0, len(records))
	for _, record := range records {
		digests = append(digests, "workflow:"+record.Key.Scope+":"+record.EventID+":"+record.ProjectionDigest)
	}
	sort.Strings(digests)
	body, err := json.Marshal(digests)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
