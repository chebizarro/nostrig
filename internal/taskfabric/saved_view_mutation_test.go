package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubSavedViewState struct {
	record   indexstore.SavedViewRecord
	found    bool
	err      error
	revision indexstore.SavedViewRecord
	list     []indexstore.SavedViewRecord
}

func (s *stubSavedViewState) LoadSavedView(context.Context, string, string) (indexstore.SavedViewRecord, bool, error) {
	return s.record, s.found, s.err
}

func (s *stubSavedViewState) LoadSavedViewRevision(context.Context, string, string) (indexstore.SavedViewRecord, bool, error) {
	return s.revision, s.revision.EventID != "", s.err
}

func (s *stubSavedViewState) ListSavedViews(context.Context, indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	return s.list, s.err
}

type savedViewFixture struct {
	ownerKey     gonostr.SecretKey
	otherKey     gonostr.SecretKey
	owner        string
	other        string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	at           time.Time
	state        *stubSavedViewState
	preparer     *SavedViewMutationPreparer
}

func newSavedViewFixture(t *testing.T) *savedViewFixture {
	t.Helper()
	var owner, other gonostr.SecretKey
	owner[31], other[31] = 61, 62
	f := &savedViewFixture{
		ownerKey: owner, otherKey: other,
		owner: owner.Public().Hex(), other: other.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubSavedViewState{},
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	f.preparer = &SavedViewMutationPreparer{State: f.state}
	return f
}

func (f *savedViewFixture) view(t *testing.T, author string, scope protocol.ViewScope, id, previous string) protocol.SavedViewV1 {
	t.Helper()
	team := ""
	if scope == protocol.ViewScopeTeam {
		team = f.team
	}
	token, err := protocol.SavedViewScopeToken(scope, f.repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.SavedViewCoordinate(author, scope, token, id)
	if err != nil {
		t.Fatal(err)
	}
	action := protocol.SavedViewActionCreate
	if scope != protocol.ViewScopePersonal {
		action = protocol.SavedViewActionShare
	}
	if previous != "" {
		action = protocol.SavedViewActionUpdate
	}
	visibility, _ := scope.Visibility()
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	}}
	return protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository, Scope: scope,
		ScopeToken: token, ID: id, Team: team, Visibility: visibility,
		ViewCoordinate: coordinate, Action: action, Owner: author,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "View " + id, TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
}

func (f *savedViewFixture) sign(t *testing.T, payload protocol.SavedViewV1, key gonostr.SecretKey, at time.Time) gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSavedViewEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return *event
}

func (f *savedViewFixture) request(event gonostr.Event, expected string) SavedViewEntityPublishRequest {
	return SavedViewEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: event,
		CommandID: strings.Repeat("a", 64), CommandSigner: event.PubKey.Hex(),
	}
}

func (f *savedViewFixture) project(t *testing.T, payload protocol.SavedViewV1, event gonostr.Event) {
	t.Helper()
	key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, ProjectionGeneration: "gen-1", View: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.record, f.state.found = record, true
}

// A root fixes the coordinate, so a create is refused unless the signer is the
// owner it names. Without this, every intent and subscription could be pointed
// at a view its supposed owner never wrote.
func TestSavedViewRootMustClaimItsOwnSignerCoordinate(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()

	own := f.sign(t, f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", ""), f.ownerKey, f.at)
	if _, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(own, "")); err != nil {
		t.Fatalf("an owner's own create was refused: %v", err)
	}

	// The payload names another principal's coordinate while this key signs it.
	foreign := f.sign(t, f.view(t, f.other, protocol.ViewScopePersonal, "my-work", ""), f.ownerKey, f.at)
	if _, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(foreign, "")); err == nil {
		t.Fatal("a create claimed another principal's root coordinate")
	}
}

// The command chooses the transition, not the payload: a share cannot be
// published under create authority or the other way round.
func TestSavedViewCommandAndActionMustAgree(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	shared := f.sign(t, f.view(t, f.owner, protocol.ViewScopeRepository, "all-open", ""), f.ownerKey, f.at)

	if _, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(shared, "")); err == nil {
		t.Fatal("a shared view was published under view/create")
	}
	if _, err := f.preparer.PrepareSavedViewShare(ctx, f.request(shared, "")); err != nil {
		t.Fatalf("a shared view was refused by view/share: %v", err)
	}
	personal := f.sign(t, f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", ""), f.ownerKey, f.at)
	if _, err := f.preparer.PrepareSavedViewShare(ctx, f.request(personal, "")); err == nil {
		t.Fatal("a personal view was published under view/share")
	}

	// The wire-level scope rule is the same statement one layer out, checked
	// before preparation because authorization runs first.
	if err := requireSavedViewMethodScope("view/create", f.view(t, f.owner, protocol.ViewScopeTeam, "sprint", "")); err == nil {
		t.Fatal("view/create admitted a team view at the authorization layer")
	}
	if err := requireSavedViewMethodScope("view/share", f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", "")); err == nil {
		t.Fatal("view/share admitted a personal view at the authorization layer")
	}
}

// Both concurrency tokens must agree with the projection, an exact
// resubmission is idempotent, and a revision no reader would ever prefer is
// refused rather than published.
func TestSavedViewUpdateCompareAndSet(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	root := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", "")
	rootEvent := f.sign(t, root, f.ownerKey, f.at)
	f.project(t, root, rootEvent)

	successor := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", rootEvent.ID.Hex())
	successor.Name = "My work (revised)"
	successorEvent := f.sign(t, successor, f.ownerKey, f.at.Add(time.Minute))

	if _, err := f.preparer.PrepareSavedViewUpdate(ctx, f.request(successorEvent, rootEvent.ID.Hex())); err != nil {
		t.Fatalf("a well-formed update was refused: %v", err)
	}

	var conflict *ConflictError
	_, err := f.preparer.PrepareSavedViewUpdate(ctx, f.request(successorEvent, strings.Repeat("9", 64)))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictStaleProjection {
		t.Fatalf("stale expected event = %v", err)
	}
	_, err = f.preparer.PrepareSavedViewUpdate(ctx, f.request(successorEvent, ""))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictStaleProjection {
		t.Fatalf("absent expected event = %v", err)
	}

	// A successor stamped at or before the revision it replaces would never win
	// replaceable resolution, so publishing it would report success for a change
	// no reader will ever see.
	stale := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", rootEvent.ID.Hex())
	stale.Name = "Backdated"
	staleEvent := f.sign(t, stale, f.ownerKey, f.at.Add(-time.Minute))
	_, err = f.preparer.PrepareSavedViewUpdate(ctx, f.request(staleEvent, rootEvent.ID.Hex()))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictStaleTimestamp {
		t.Fatalf("backdated successor = %v", err)
	}

	// A second root for a projected identity is a conflict; re-submitting the
	// exact bytes already projected is idempotent rather than a conflict.
	secondRoot := f.sign(t, root, f.ownerKey, f.at.Add(2*time.Minute))
	_, err = f.preparer.PrepareSavedViewCreate(ctx, f.request(secondRoot, ""))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictAlreadyExists {
		t.Fatalf("duplicate root = %v", err)
	}
	bundle, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(rootEvent, ""))
	if err != nil || bundle == nil || !bundle.Unchanged {
		t.Fatalf("an exact resubmission was not idempotent: bundle=%#v err=%v", bundle, err)
	}
}

// Deletion is terminal at the service too: a successor of a tombstone is a
// decided conflict rather than a revision that quietly resurrects the identity.
func TestSavedViewDeletionIsTerminalAtPublication(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	root := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", "")
	rootEvent := f.sign(t, root, f.ownerKey, f.at)
	f.project(t, root, rootEvent)

	tombstone := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", rootEvent.ID.Hex())
	tombstone.Action = protocol.SavedViewActionDelete
	tombstone.Filter, tombstone.Sort, tombstone.Display = nil, nil, nil
	tombstoneEvent := f.sign(t, tombstone, f.ownerKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareSavedViewDelete(ctx, f.request(tombstoneEvent, rootEvent.ID.Hex())); err != nil {
		t.Fatalf("deleting a live view was refused: %v", err)
	}

	f.project(t, tombstone, tombstoneEvent)
	revived := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", tombstoneEvent.ID.Hex())
	revived.Name = "Back from the dead"
	revivedEvent := f.sign(t, revived, f.ownerKey, f.at.Add(2*time.Minute))
	var conflict *ConflictError
	_, err := f.preparer.PrepareSavedViewUpdate(ctx, f.request(revivedEvent, tombstoneEvent.ID.Hex()))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictDeleted {
		t.Fatalf("reviving a tombstone = %v", err)
	}
}

// One author's root holds the addressable identity; another author publishing
// at the same `d` value is a conflict rather than a second view.
func TestSavedViewIdentityConflictIsReported(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	mine := f.view(t, f.owner, protocol.ViewScopeRepository, "all-open", "")
	mineEvent := f.sign(t, mine, f.ownerKey, f.at)
	f.project(t, mine, mineEvent)

	theirs := f.view(t, f.other, protocol.ViewScopeRepository, "all-open", "")
	theirsEvent := f.sign(t, theirs, f.otherKey, f.at.Add(time.Minute))
	var conflict *ConflictError
	_, err := f.preparer.PrepareSavedViewShare(ctx, f.request(theirsEvent, ""))
	if !errors.As(err, &conflict) || conflict.Reason != SavedViewConflictIdentityConflict {
		t.Fatalf("competing root = %v", err)
	}
}

// The service never publishes bytes it did not receive: the bundle carries the
// caller's exact event and a digest of its own data.
func TestSavedViewBundleRepublishesExactBytes(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	payload := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", "")
	event := f.sign(t, payload, f.ownerKey, f.at)
	bundle, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(event, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.EntityEvent == nil || bundle.EntityEvent.ID.Hex() != event.ID.Hex() {
		t.Fatal("the bundle does not carry the caller's own event")
	}
	if bundle.ResourceKind != ResourceKindSavedView || bundle.ResourceID != payload.ViewCoordinate {
		t.Fatalf("bundle resource = %s/%s", bundle.ResourceKind, bundle.ResourceID)
	}
	if bundle.Repository != f.repository {
		t.Fatalf("bundle repository = %s", bundle.Repository)
	}
	// A command signed by somebody other than the entity's signer is refused:
	// the two identities are the same statement, and letting them differ would
	// let one key submit another key's view.
	foreign := f.request(event, "")
	foreign.CommandSigner = f.other
	if _, err := f.preparer.PrepareSavedViewCreate(ctx, foreign); err == nil {
		t.Fatal("a command signed by another key published this view")
	}
}
