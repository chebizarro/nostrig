package viewquery_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

// acceptanceAuthorizer admits every event. Who may publish a view is proven in
// internal/coordination and internal/taskfabric; this file proves the pipeline
// those decisions sit in front of.
type acceptanceAuthorizer struct{}

func (acceptanceAuthorizer) allow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a acceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a acceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a acceptanceAuthorizer) DecideSavedView(context.Context, indexer.AuthorizedEvent, protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a acceptanceAuthorizer) DecideViewUserIntent(context.Context, indexer.AuthorizedEvent, protocol.ViewUserIntentV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}

type acceptanceScenario struct {
	key        gonostr.SecretKey
	owner      string
	repository string
	policy     string
	coordinate string
	at         time.Time
	store      *indexsqlite.Store
	index      *indexer.Indexer
}

func newAcceptanceScenario(t *testing.T) *acceptanceScenario {
	t.Helper()
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 91
	s := &acceptanceScenario{key: key, owner: key.Public().Hex(), at: time.Unix(1_772_962_200, 0).UTC()}
	s.repository = "30617:" + s.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.owner + ":" + policyD
	if s.coordinate, err = protocol.SavedViewCoordinate(s.owner, protocol.ViewScopePersonal, s.repository, "my-work"); err != nil {
		t.Fatal(err)
	}

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s.store = store
	s.index, err = indexer.New(store, acceptanceAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "acceptance"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *acceptanceScenario) view() protocol.SavedViewV1 {
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	}}
	return protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: s.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: s.repository, ID: "my-work",
		ViewCoordinate: s.coordinate, Action: protocol.SavedViewActionCreate, Owner: s.owner,
		Visibility: protocol.ViewVisibilityPersonal,
		Policy:     s.policy, PolicyEventID: strings.Repeat("c", 64),
		Name: "My work", TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
		},
	}
}

// writeTasks materializes a task set into one generation. Signed task
// operations and their checkpoints are proven end to end in the materializer
// and indexer suites; what this file needs from them is the projected state a
// view is answered from, so it writes that directly.
func (s *acceptanceScenario) writeTasks(t *testing.T, generation string, states []protocol.TaskStateV3) {
	t.Helper()
	ctx := context.Background()
	revisions := map[string]uint64{}
	if err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, state := range states {
			existing, _, e := tx.Task(ctx, indexstore.TaskKey{Repository: s.repository, TaskID: state.ID}, generation)
			if e != nil {
				return e
			}
			revisions[state.ID] = existing.RowRevision
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, state := range states {
			record, err := taskRecordFor(generation, state)
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, revisions[state.ID]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func taskRecordFor(generation string, state protocol.TaskStateV3) (indexstore.TaskRecord, error) {
	record, err := taskRecord(state)
	if err != nil {
		return indexstore.TaskRecord{}, err
	}
	record.ProjectionGeneration = generation
	return indexstore.CanonicalTaskRecord(record)
}

func (s *acceptanceScenario) activeGeneration(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	var generation string
	if err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		value, ok, err := tx.ActiveGeneration(ctx, s.repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		generation = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return generation
}

func (s *acceptanceScenario) ingest(t *testing.T, event *gonostr.Event) {
	t.Helper()
	result, err := s.index.Ingest(context.Background(), indexer.SourceEnvelope{Event: event})
	if err != nil {
		t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
	}
	if result.Status != indexer.IngestApplied {
		t.Fatalf("ingest %s status=%q reason=%q", event.ID.Hex(), result.Status, result.Reason)
	}
}

// TestSavedViewEndToEndAcceptance is the bead's acceptance criterion.
//
// A view is published as a signed entity and projected; it answers identically
// through the compiled path and through the pure reference path a browser has;
// one principal records a subscription intent pinned to that exact revision; a
// task changes so that the view's membership changes; and the delta evidence
// names exactly which tasks entered and which left, reproducibly.
//
// Nothing here delivers a notification, and nothing here can: the last step
// produces evidence, and the workstream that consumes it decides what to do
// about it.
func TestSavedViewEndToEndAcceptance(t *testing.T) {
	ctx := context.Background()
	s := newAcceptanceScenario(t)

	// 1. Publish. The service verifies the caller's own signed bytes and
	// prepares the publication; the indexer projects the very same event.
	view := s.view()
	viewEvent, err := nostrig.BuildSavedViewEntityEvent(view, s.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewEvent.Sign(s.key); err != nil {
		t.Fatal(err)
	}
	preparer := &taskfabric.SavedViewMutationPreparer{
		State: taskfabric.IndexstoreSavedViewStateRepository{Store: s.store},
	}
	bundle, err := preparer.PrepareSavedViewCreate(ctx, taskfabric.SavedViewEntityPublishRequest{
		Repository: s.repository, SignedEntity: *viewEvent,
		CommandID: strings.Repeat("a", 64), CommandSigner: s.owner,
	})
	if err != nil {
		t.Fatalf("publication refused: %v", err)
	}
	if bundle.EntityEvent.ID.Hex() != viewEvent.ID.Hex() {
		t.Fatal("the service did not republish the caller's own bytes")
	}
	s.ingest(t, viewEvent)

	generationA := s.activeGeneration(t)
	todo := func(id string) protocol.TaskStateV3 {
		return protocol.TaskStateV3{
			ID: id, Repository: s.repository, Title: id, Status: "todo",
			StatusCategory: protocol.StatusUnstarted,
		}
	}
	done := func(id string) protocol.TaskStateV3 {
		state := todo(id)
		state.Status, state.StatusCategory = "done", protocol.StatusCompleted
		return state
	}
	s.writeTasks(t, generationA, []protocol.TaskStateV3{todo("t-1"), done("t-2"), todo("t-3")})

	// 2. Run, both ways. The projected revision is what is run, not the payload
	// the test happens to hold.
	record, found, err := taskfabric.IndexstoreSavedViewStateRepository{Store: s.store}.
		LoadSavedView(ctx, s.repository, s.coordinate)
	if err != nil || !found {
		t.Fatalf("the published view is not projected: found=%t err=%v", found, err)
	}
	if record.EventID != viewEvent.ID.Hex() || record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("projected revision = %s/%s", record.EventID, record.Completeness)
	}
	runner := viewquery.Runner{Store: s.store}
	indexed, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: s.repository, View: record.View, ViewEventID: record.EventID, EvaluatedAt: s.at,
	})
	if err != nil {
		t.Fatalf("indexed run: %v", err)
	}
	reference, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: s.repository, View: record.View, ViewEventID: record.EventID,
		EvaluatedAt: s.at, ForceReference: true,
	})
	if err != nil {
		t.Fatalf("reference run: %v", err)
	}
	want := []string{"t-1", "t-3"}
	if got := viewquery.SortedTaskIDs(indexed.Evaluation.Matches); !reflect.DeepEqual(got, want) {
		t.Fatalf("indexed matches = %v", got)
	}
	if indexed.Evaluation.Evidence.ResultDigest != reference.Evaluation.Evidence.ResultDigest {
		t.Fatal("the indexed and reference paths disagree about what this view contains")
	}
	if indexed.Path != viewquery.RunPathIndexed || reference.Path != viewquery.RunPathReference {
		t.Fatalf("paths = %q / %q", indexed.Path, reference.Path)
	}

	// 3. Subscribe. One principal's own intent, pinned to the exact revision it
	// subscribed to, published and projected like any other signed state.
	intentID, err := protocol.ViewUserIntentID(s.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	intent := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: s.repository, Owner: s.owner,
		ViewCoordinate: s.coordinate, IntentID: intentID, Action: protocol.ViewIntentSubscribe,
		Policy: s.policy, PolicyEventID: strings.Repeat("c", 64),
		Subscription: &protocol.ViewSubscriptionV1{
			Enabled:     true,
			Target:      protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetPrincipal, Principal: s.owner},
			ViewEventID: record.EventID,
		},
	}
	intentEvent, err := nostrig.BuildViewUserIntentEntityEvent(intent, s.at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := intentEvent.Sign(s.key); err != nil {
		t.Fatal(err)
	}
	intentPreparer := &taskfabric.ViewUserIntentMutationPreparer{
		State: taskfabric.IndexstoreViewUserIntentStateRepository{Store: s.store},
	}
	if _, err := intentPreparer.PrepareViewUserIntent(ctx, taskfabric.ViewUserIntentPublishRequest{
		Repository: s.repository, SignedEntity: *intentEvent,
		CommandID: strings.Repeat("b", 64), CommandSigner: s.owner,
	}); err != nil {
		t.Fatalf("subscription refused: %v", err)
	}
	s.ingest(t, intentEvent)

	projectedIntent, found, err := taskfabric.IndexstoreViewUserIntentStateRepository{Store: s.store}.
		LoadViewUserIntent(ctx, indexstore.ViewUserIntentKey{
			Repository: s.repository, Owner: s.owner, IntentID: intentID,
		})
	if err != nil || !found {
		t.Fatalf("the subscription is not projected: found=%t err=%v", found, err)
	}
	if !projectedIntent.Subscribed() || projectedIntent.Intent.Subscription.ViewEventID != record.EventID {
		t.Fatalf("projected subscription = %+v", projectedIntent.Intent.Subscription)
	}

	// 4. A task changes so the membership changes. The new state of the world is
	// a second generation, which is exactly what a delta compares.
	generationB := "acceptance-generation-b"
	if err := s.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: s.repository, GenerationID: generationB, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generationB)),
		})
	}); err != nil {
		t.Fatal(err)
	}
	// t-1 was finished and leaves; t-2 was reopened and enters; t-3 is untouched.
	s.writeTasks(t, generationB, []protocol.TaskStateV3{done("t-1"), todo("t-2"), todo("t-3")})

	// 5. The delta names exactly what entered and what left, and says so the
	// same way every time it is asked.
	deltaRequest := viewquery.DeltaRequest{
		Repository: s.repository, View: record.View, ViewEventID: record.EventID,
		FromGeneration: generationA, ToGeneration: generationB,
		FromAt: s.at, ToAt: s.at.Add(time.Hour),
	}
	delta, err := runner.MembershipDelta(ctx, deltaRequest)
	if err != nil {
		t.Fatalf("membership delta: %v", err)
	}
	if !reflect.DeepEqual(delta.Entered, []string{"t-2"}) || !reflect.DeepEqual(delta.Left, []string{"t-1"}) {
		t.Fatalf("entered=%v left=%v", delta.Entered, delta.Left)
	}
	if delta.Unchanged != 1 {
		t.Fatalf("unchanged = %d", delta.Unchanged)
	}
	if delta.ViewEventID != record.EventID || delta.ViewEventID != projectedIntent.Intent.Subscription.ViewEventID {
		t.Fatal("the delta does not answer the revision the subscription pinned")
	}
	if delta.From.GenerationID != generationA || delta.To.GenerationID != generationB {
		t.Fatalf("delta generations = %s -> %s", delta.From.GenerationID, delta.To.GenerationID)
	}

	// Recomputing it is the same statement, which is what lets a consumer check
	// a delta it was handed rather than trust it.
	again, err := runner.MembershipDelta(ctx, deltaRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delta, again) || delta.Digest != again.Digest {
		t.Fatal("recomputing the delta produced a different statement")
	}

	// A generation this workspace does not hold is a refusal, not a fallback to
	// the active one: silently comparing two states that were never adjacent is
	// how a delta comes to name tasks that never moved.
	missing := deltaRequest
	missing.FromGeneration = "generation-that-does-not-exist"
	if _, err := runner.MembershipDelta(ctx, missing); err == nil {
		t.Fatal("a delta was computed against a generation that does not exist")
	}

	// And the artifact stays evidence: no delivery, anywhere in it.
	if delta.Schema != savedview.SchemaMembershipDeltaV1 {
		t.Fatalf("delta schema = %q", delta.Schema)
	}
}
