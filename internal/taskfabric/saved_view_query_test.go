package taskfabric

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

func (f *savedViewFixture) record(t *testing.T, payload protocol.SavedViewV1, eventID string) indexstore.SavedViewRecord {
	t.Helper()
	key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, ProjectionGeneration: "gen-1", View: payload, EventID: eventID,
		Author: payload.Owner, CreatedAt: f.at.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func viewQueryDescriptor(t *testing.T, name string) MethodDescriptor {
	t.Helper()
	descriptor, ok := methodDescriptor(name)
	if !ok {
		t.Fatalf("method %s is not registered", name)
	}
	return descriptor
}

// A personal view is visible to its owner and to nobody else, and a listing
// filters before it returns rather than after: the number of rows would
// otherwise disclose that somebody else's personal views exist.
func TestPersonalViewsAreVisibleOnlyToTheirOwner(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	mine := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", "")
	theirs := f.view(t, f.other, protocol.ViewScopePersonal, "theirs", "")
	shared := f.view(t, f.owner, protocol.ViewScopeRepository, "all-open", "")
	f.state.list = []indexstore.SavedViewRecord{
		f.record(t, mine, strings.Repeat("1", 64)),
		f.record(t, theirs, strings.Repeat("2", 64)),
		f.record(t, shared, strings.Repeat("3", 64)),
	}
	handler := &Handler{SavedViews: f.state}

	result, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/list"),
		map[string]any{"repo_addr": f.repository}, f.owner, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listing, ok := result.(SavedViewListResult)
	if !ok {
		t.Fatalf("result type %T", result)
	}
	if len(listing.Views) != 2 {
		t.Fatalf("owner saw %d views, want their own plus the shared one", len(listing.Views))
	}
	for _, view := range listing.Views {
		if view.ID == "theirs" {
			t.Fatal("a listing disclosed another principal's personal view")
		}
	}

	// The same listing, read by the other principal, shows the opposite half.
	result, err = handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/list"),
		map[string]any{"repo_addr": f.repository}, f.other, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listing = result.(SavedViewListResult)
	if len(listing.Views) != 2 {
		t.Fatalf("other principal saw %d views", len(listing.Views))
	}
	for _, view := range listing.Views {
		if view.ID == "mine" {
			t.Fatal("a listing disclosed another principal's personal view")
		}
	}
}

// A read of somebody else's personal view is refused exactly as a read of a
// view that does not exist: telling a caller that it exists but is not theirs
// is itself a disclosure.
func TestReadingAnotherPrincipalsPersonalViewLooksLikeAbsence(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	theirs := f.view(t, f.other, protocol.ViewScopePersonal, "theirs", "")
	f.state.record, f.state.found = f.record(t, theirs, strings.Repeat("2", 64)), true
	handler := &Handler{SavedViews: f.state}

	result, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/get"),
		map[string]any{"repo_addr": f.repository, "view": theirs.ViewCoordinate}, f.owner, f.at)
	if err != nil {
		t.Fatal(err)
	}
	read := result.(SavedViewReadResult)
	if read.Found || read.View != nil {
		t.Fatal("a foreign personal view was disclosed")
	}

	// Its own owner reads it normally.
	result, err = handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/get"),
		map[string]any{"repo_addr": f.repository, "view": theirs.ViewCoordinate}, f.other, f.at)
	if err != nil {
		t.Fatal(err)
	}
	read = result.(SavedViewReadResult)
	if !read.Found || read.View == nil || read.View.Owner != f.other {
		t.Fatalf("owner read = %#v", read)
	}
	// The whole signed payload travels, because a relay-direct client needs the
	// AST itself rather than a rendering of it.
	if read.View.Definition.Filter == nil {
		t.Fatal("the read dropped the filter the client has to evaluate")
	}
}

// A pinned revision must belong to the view it was asked for, or a caller could
// read any revision in the repository by naming a view it can already see.
func TestPinnedRevisionMustBelongToTheNamedView(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	mine := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", "")
	theirs := f.view(t, f.other, protocol.ViewScopePersonal, "theirs", "")
	f.state.revision = f.record(t, theirs, strings.Repeat("2", 64))
	handler := &Handler{SavedViews: f.state}

	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/get"),
		map[string]any{
			"repo_addr": f.repository, "view": mine.ViewCoordinate,
			"event_id": strings.Repeat("2", 64),
		}, f.owner, f.at); err == nil {
		t.Fatal("a revision of another view was returned under this view's coordinate")
	}
}

// A run refuses what it cannot answer honestly: a tombstone has no question,
// and a qualified projection is not run unless the caller accepted that.
func TestRunRefusesTombstonesAndUnsettledRevisions(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	handler := &Handler{SavedViews: f.state, SavedViewRuns: stubViewRunner{}}

	tombstone := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", strings.Repeat("1", 64))
	tombstone.Action = protocol.SavedViewActionDelete
	tombstone.Filter, tombstone.Sort, tombstone.Display = nil, nil, nil
	f.state.record, f.state.found = f.record(t, tombstone, strings.Repeat("2", 64)), true
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/run"),
		map[string]any{
			"repo_addr": f.repository, "view": tombstone.ViewCoordinate, "include_deleted": "true",
		}, f.owner, f.at); err == nil {
		t.Fatal("a deleted view was run")
	}

	live := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", "")
	record := f.record(t, live, strings.Repeat("3", 64))
	record.Completeness = indexstore.CompletenessPendingParents
	record.Reason = indexstore.ReasonMissingParent
	requalified, err := indexstore.CanonicalSavedViewRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	f.state.record, f.state.found = requalified, true
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/run"),
		map[string]any{"repo_addr": f.repository, "view": live.ViewCoordinate}, f.owner, f.at); err == nil {
		t.Fatal("a view whose own revision is unsettled was run without allow_incomplete")
	}
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/run"),
		map[string]any{
			"repo_addr": f.repository, "view": live.ViewCoordinate, "allow_incomplete": "true",
		}, f.owner, f.at); err != nil {
		t.Fatalf("an explicitly qualified run was refused: %v", err)
	}
}

// A run with no runner attached refuses rather than reporting no matches: "this
// view matches nothing" and "this deployment cannot run views" are different
// answers.
func TestRunWithoutARunnerRefuses(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	live := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", "")
	f.state.record, f.state.found = f.record(t, live, strings.Repeat("3", 64)), true
	handler := &Handler{SavedViews: f.state}
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/run"),
		map[string]any{"repo_addr": f.repository, "view": live.ViewCoordinate}, f.owner, f.at); err == nil {
		t.Fatal("a run without a runner reported an answer")
	}
}

// The membership-delta method is the notification workstream's contract, and
// the boundary is enforced by what it can do: it derives evidence, refuses
// anything it cannot answer exhaustively, and has no way to deliver.
func TestMembershipDeltaMethodProducesEvidenceAndNothingElse(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	live := f.view(t, f.owner, protocol.ViewScopePersonal, "mine", "")
	f.state.record, f.state.found = f.record(t, live, strings.Repeat("3", 64)), true
	descriptor := viewQueryDescriptor(t, "view/membership-delta")
	params := map[string]any{
		"repo_addr": f.repository, "view": live.ViewCoordinate,
		"from_generation": "gen-1", "to_generation": "gen-2",
	}

	// No delta service attached: a refusal, never an empty delta. "Nothing
	// changed" and "this deployment cannot tell" are different answers.
	handler := &Handler{SavedViews: f.state}
	if _, err := handler.dispatchSavedViewQuery(ctx, descriptor, params, f.owner, f.at); err == nil {
		t.Fatal("a delta was reported with no service attached")
	}

	deltas := &stubViewDeltas{}
	handler = &Handler{SavedViews: f.state, SavedViewDeltas: deltas}
	result, err := handler.dispatchSavedViewQuery(ctx, descriptor, params, f.owner, f.at)
	if err != nil {
		t.Fatal(err)
	}
	delta, ok := result.(savedview.MembershipDelta)
	if !ok {
		t.Fatalf("result type %T", result)
	}
	if delta.Schema != savedview.SchemaMembershipDeltaV1 {
		t.Fatalf("schema = %q", delta.Schema)
	}
	if deltas.request.FromGeneration != "gen-1" || deltas.request.ToGeneration != "gen-2" {
		t.Fatalf("generations = %+v", deltas.request)
	}
	if deltas.request.ViewEventID != f.state.record.EventID {
		t.Fatal("the delta was not pinned to the projected revision")
	}
	// The parameters a delivery decision would need are not in this method's
	// contract at all, so no caller can smuggle one through it.
	for _, forbidden := range []string{"recipient", "channel", "target", "deliver", "notify", "cursor"} {
		for _, name := range append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...) {
			if strings.Contains(name, forbidden) {
				t.Fatalf("view/membership-delta accepts a delivery parameter %q", name)
			}
		}
	}

	// A view whose own revision is unsettled has no honest delta, and there is
	// no allow_incomplete escape here: the consumer notifies people.
	unsettled := f.record(t, live, strings.Repeat("3", 64))
	unsettled.Completeness = indexstore.CompletenessPendingParents
	unsettled.Reason = indexstore.ReasonMissingParent
	requalified, err := indexstore.CanonicalSavedViewRecord(unsettled)
	if err != nil {
		t.Fatal(err)
	}
	f.state.record = requalified
	if _, err := handler.dispatchSavedViewQuery(ctx, descriptor,
		map[string]any{
			"repo_addr": f.repository, "view": live.ViewCoordinate,
			"from_generation": "gen-1", "to_generation": "gen-2", "allow_incomplete": "true",
		}, f.owner, f.at); err == nil {
		t.Fatal("a delta was computed over an unsettled view revision")
	}
}

// A delta about somebody else's personal view is refused exactly as a read of
// it is: visibility is one rule, applied wherever a view is resolved.
func TestMembershipDeltaHonoursVisibility(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	theirs := f.view(t, f.other, protocol.ViewScopePersonal, "theirs", "")
	f.state.record, f.state.found = f.record(t, theirs, strings.Repeat("2", 64)), true
	handler := &Handler{SavedViews: f.state, SavedViewDeltas: &stubViewDeltas{}}
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/membership-delta"),
		map[string]any{
			"repo_addr": f.repository, "view": theirs.ViewCoordinate,
			"from_generation": "gen-1", "to_generation": "gen-2",
		}, f.owner, f.at); err == nil {
		t.Fatal("a delta disclosed another principal's personal view")
	}
}

type stubViewDeltas struct{ request viewquery.DeltaRequest }

func (s *stubViewDeltas) MembershipDelta(_ context.Context, request viewquery.DeltaRequest) (savedview.MembershipDelta, error) {
	s.request = request
	return savedview.MembershipDelta{
		Schema: savedview.SchemaMembershipDeltaV1, Repository: request.Repository,
		ViewCoordinate: request.View.ViewCoordinate, ViewEventID: request.ViewEventID,
		From: savedview.MembershipSide{GenerationID: request.FromGeneration},
		To:   savedview.MembershipSide{GenerationID: request.ToGeneration},
	}, nil
}

type stubViewRunner struct{}

func (stubViewRunner) Run(_ context.Context, request viewquery.RunRequest) (viewquery.RunResult, error) {
	return viewquery.RunResult{
		Path: viewquery.RunPathReference, Repository: request.Repository, Generation: "gen-1",
		Evaluation: savedview.EvaluationResult{
			Matches: []savedview.Match{},
			Evidence: savedview.EvaluationEvidence{
				Schema: savedview.SchemaEvaluationEvidenceV1, Repository: request.Repository,
				GenerationID: "gen-1", ViewCoordinate: request.View.ViewCoordinate,
				ViewEventID: request.ViewEventID, EvaluatedAt: request.EvaluatedAt.Unix(),
				TimeZone: request.View.TimeZone, Complete: true,
			},
		},
	}, nil
}
