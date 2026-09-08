package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// savedViewTestAuthorizer allows every view and every intent. Signer authority
// is a separate workstream; this file exercises projection, not policy.
type savedViewTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *savedViewTestAuthorizer) DecideSavedView(context.Context, AuthorizedEvent, protocol.SavedViewV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *savedViewTestAuthorizer) DecideViewUserIntent(context.Context, AuthorizedEvent, protocol.ViewUserIntentV1) (AuthorizationResult, error) {
	return a.decide()
}

type savedViewScenario struct {
	owner        gonostr.SecretKey
	ownerPub     string
	rival        gonostr.SecretKey
	rivalPub     string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	at           time.Time
	events       []*gonostr.Event
}

func newSavedViewScenario(t *testing.T) *savedViewScenario {
	t.Helper()
	var owner, rival gonostr.SecretKey
	owner[31], rival[31] = 81, 82
	s := &savedViewScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		rival: rival, rivalPub: rival.Public().Hex(),
		policyEvent: hexKey(0xc2), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	if s.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, s.ownerPub, s.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if s.team, err = protocol.EntityCoordinate(protocol.EntityTeam, s.ownerPub, s.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *savedViewScenario) coordinate(t *testing.T, author string, scope protocol.ViewScope, token, id string) string {
	t.Helper()
	coordinate, err := protocol.SavedViewCoordinate(author, scope, token, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

// view builds one saved-view payload in the requested scope.
func (s *savedViewScenario) view(t *testing.T, author string, scope protocol.ViewScope, id, previous string) protocol.SavedViewV1 {
	t.Helper()
	token := s.repository
	team := ""
	if scope == protocol.ViewScopeTeam {
		token, team = s.team, s.team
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
		Schema: protocol.SchemaSavedViewV1, Repository: s.repository,
		Scope: scope, ScopeToken: token, ID: id, Team: team, Visibility: visibility,
		ViewCoordinate: s.coordinate(t, author, scope, token, id),
		Action:         action, Owner: author,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		Name: "View " + id, TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
		},
	}
}

func (s *savedViewScenario) tombstone(t *testing.T, author string, scope protocol.ViewScope, id, previous string) protocol.SavedViewV1 {
	t.Helper()
	payload := s.view(t, author, scope, id, previous)
	payload.Action = protocol.SavedViewActionDelete
	payload.Filter, payload.Sort, payload.Display = nil, nil, nil
	return payload
}

func (s *savedViewScenario) intent(t *testing.T, author, viewCoordinate string, action protocol.ViewIntentAction, previous, viewEvent string) protocol.ViewUserIntentV1 {
	t.Helper()
	intentID, err := protocol.ViewUserIntentID(viewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: s.repository, Owner: author,
		ViewCoordinate: viewCoordinate, IntentID: intentID, Action: action,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
	}
	switch action {
	case protocol.ViewIntentFavorite:
		payload.Favorite = true
	case protocol.ViewIntentSubscribe, protocol.ViewIntentUnsubscribe:
		payload.Favorite = true
		payload.Subscription = &protocol.ViewSubscriptionV1{
			Enabled:     action == protocol.ViewIntentSubscribe,
			Target:      protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetPrincipal, Principal: author},
			ViewEventID: viewEvent,
		}
	}
	return payload
}

func (s *savedViewScenario) signView(t *testing.T, payload protocol.SavedViewV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSavedViewEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

func (s *savedViewScenario) signIntent(t *testing.T, payload protocol.ViewUserIntentV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildViewUserIntentEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

// build assembles all three view scopes, a successor revision, a tombstone, and
// one principal's intent: the smallest scenario that exercises every rule the
// fold has.
func (s *savedViewScenario) build(t *testing.T) {
	t.Helper()
	personal := s.signView(t, s.view(t, s.ownerPub, protocol.ViewScopePersonal, "my-work", ""), s.owner, s.at)
	renamed := s.view(t, s.ownerPub, protocol.ViewScopePersonal, "my-work", personal.ID.Hex())
	renamed.Name = "My work (revised)"
	s.signView(t, renamed, s.owner, s.at.Add(time.Minute))

	s.signView(t, s.view(t, s.ownerPub, protocol.ViewScopeRepository, "all-open", ""), s.owner, s.at.Add(2*time.Minute))
	s.signView(t, s.view(t, s.ownerPub, protocol.ViewScopeTeam, "sprint", ""), s.owner, s.at.Add(3*time.Minute))

	// A view opened and then deleted: the tombstone is the current revision and
	// the identity is spent.
	retired := s.signView(t, s.view(t, s.ownerPub, protocol.ViewScopeRepository, "retired", ""), s.owner, s.at.Add(4*time.Minute))
	s.signView(t, s.tombstone(t, s.ownerPub, protocol.ViewScopeRepository, "retired", retired.ID.Hex()), s.owner, s.at.Add(5*time.Minute))

	// One principal's own intent about the team view, favorited then subscribed.
	teamView := s.coordinate(t, s.ownerPub, protocol.ViewScopeTeam, s.team, "sprint")
	favorite := s.signIntent(t, s.intent(t, s.rivalPub, teamView, protocol.ViewIntentFavorite, "", ""), s.rival, s.at.Add(6*time.Minute))
	s.signIntent(t, s.intent(t, s.rivalPub, teamView, protocol.ViewIntentSubscribe, favorite.ID.Hex(), personal.ID.Hex()), s.rival, s.at.Add(7*time.Minute))
}

func newSavedViewIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &savedViewTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

// savedViewFingerprint is the deterministic evidence two ingests must agree on.
func savedViewFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		views, err := tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{Repository: repository, IncludeDeleted: true})
		if err != nil {
			return err
		}
		for _, record := range views {
			lines = append(lines, strings.Join([]string{
				"view", record.Key.ScopeToken, record.Key.EntityID, record.Coordinate, record.EventID,
				record.ProjectionDigest, string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		revisions, err := tx.ListSavedViewRevisions(ctx, generation, indexstore.SavedViewQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range revisions {
			lines = append(lines, strings.Join([]string{
				"revision", record.Coordinate, record.EventID,
				string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		intents, err := tx.ListViewUserIntents(ctx, generation, indexstore.ViewUserIntentQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range intents {
			lines = append(lines, strings.Join([]string{
				"intent", record.Key.Owner, record.Key.IntentID, record.EventID, record.ProjectionDigest,
				string(record.Completeness), string(record.Reason),
			}, ":"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	body, err := json.Marshal(lines)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func savedViewRecordFor(t *testing.T, store indexstore.Store, repository, coordinate string) (indexstore.SavedViewRecord, bool) {
	t.Helper()
	ctx := context.Background()
	key, err := indexstore.SavedViewKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	var record indexstore.SavedViewRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.SavedView(ctx, key, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

// TestSavedViewProjectionIsPermutationIndependent is the item's acceptance
// criterion: the same signed view and intent events, ingested in any order,
// produce the same current revisions, the same qualifications, and the same
// projection digests.
func TestSavedViewProjectionIsPermutationIndependent(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "canonical.db"))
	ingestAll(t, idx, scenario.events)
	want := savedViewFingerprint(t, store, scenario.repository)

	for index, permutation := range permuteEvents(scenario.events) {
		other, otherStore := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "permutation.db"))
		ingestAll(t, other, permutation)
		if got := savedViewFingerprint(t, otherStore, scenario.repository); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
}

// Every view in a settled scenario is complete, the successor revision won its
// identity, and all three scopes are projected side by side.
func TestSettledSavedViewsAreCompleteInEveryScope(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "settled.db"))
	ingestAll(t, idx, scenario.events)

	cases := []struct {
		scope protocol.ViewScope
		token string
		id    string
	}{
		{protocol.ViewScopePersonal, scenario.repository, "my-work"},
		{protocol.ViewScopeRepository, scenario.repository, "all-open"},
		{protocol.ViewScopeTeam, scenario.team, "sprint"},
	}
	for _, candidate := range cases {
		coordinate := scenario.coordinate(t, scenario.ownerPub, candidate.scope, candidate.token, candidate.id)
		record, found := savedViewRecordFor(t, store, scenario.repository, coordinate)
		if !found {
			t.Fatalf("%s view %s is not projected", candidate.scope, candidate.id)
		}
		if record.Completeness != indexstore.CompletenessComplete || record.Reason != "" {
			t.Fatalf("%s view = %s/%s", candidate.scope, record.Completeness, record.Reason)
		}
		if record.View.Scope != candidate.scope {
			t.Fatalf("%s view projected as %s", candidate.scope, record.View.Scope)
		}
	}

	personal := scenario.coordinate(t, scenario.ownerPub, protocol.ViewScopePersonal, scenario.repository, "my-work")
	record, _ := savedViewRecordFor(t, store, scenario.repository, personal)
	if record.View.Name != "My work (revised)" {
		t.Fatalf("current personal view name = %q", record.View.Name)
	}

	// A personal and a repository view share the repository anchor, so the
	// listing has to be able to separate them; that is what the scope prefix in
	// the entity id is for.
	ctx := context.Background()
	var shared []indexstore.SavedViewRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		shared, err = tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{
			Repository: scenario.repository, ScopeToken: scenario.repository, Scope: protocol.ViewScopeRepository,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(shared) != 1 || shared[0].View.ID != "all-open" {
		t.Fatalf("repository-scoped listing = %d rows", len(shared))
	}
}

// Deletion is terminal. The tombstone is the current revision, it is excluded
// from ordinary listings, and a successor of it is refused rather than
// resurrecting the identity.
func TestDeletedSavedViewIsTerminal(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "deleted.db"))
	ingestAll(t, idx, scenario.events)

	coordinate := scenario.coordinate(t, scenario.ownerPub, protocol.ViewScopeRepository, scenario.repository, "retired")
	record, found := savedViewRecordFor(t, store, scenario.repository, coordinate)
	if !found || !record.Deleted() {
		t.Fatalf("tombstone found=%t deleted=%t", found, record.Deleted())
	}

	ctx := context.Background()
	var live []indexstore.SavedViewRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		live, err = tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{Repository: scenario.repository})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range live {
		if candidate.View.ID == "retired" {
			t.Fatal("a tombstone appeared in an ordinary listing")
		}
	}

	// A revision claiming to succeed the tombstone is retained and refused; the
	// projection keeps naming the tombstone.
	tombstoneEvent := scenario.events[5]
	revived := scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "retired", tombstoneEvent.ID.Hex())
	revived.Name = "Back from the dead"
	event, err := nostrig.BuildSavedViewEntityEvent(revived, scenario.at.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(scenario.owner); err != nil {
		t.Fatal(err)
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonViewSuccessionInvalid {
		t.Fatalf("reviving a deleted view = %s/%s", result.Status, result.Reason)
	}
	after, _ := savedViewRecordFor(t, store, scenario.repository, coordinate)
	if !after.Deleted() {
		t.Fatal("a refused successor changed the projection")
	}
}

// A revision whose predecessor has not arrived is retained and pending, and the
// predecessor's later arrival releases it with no replay path.
func TestSavedViewPendingPredecessorReleasesOnArrival(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	root := scenario.events[0]
	withheld := make([]*gonostr.Event, 0, len(scenario.events)-1)
	for _, event := range scenario.events {
		if event.ID == root.ID {
			continue
		}
		withheld = append(withheld, event)
	}

	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "pending.db"))
	ingestAll(t, idx, withheld)
	coordinate := scenario.coordinate(t, scenario.ownerPub, protocol.ViewScopePersonal, scenario.repository, "my-work")
	record, found := savedViewRecordFor(t, store, scenario.repository, coordinate)
	if found {
		t.Fatalf("a view with only a pending revision was projected as current: %s", record.EventID)
	}

	ingestAll(t, idx, []*gonostr.Event{root})
	record, found = savedViewRecordFor(t, store, scenario.repository, coordinate)
	if !found || record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("after the root arrived: found=%t completeness=%s", found, record.Completeness)
	}
	if record.View.Name != "My work (revised)" {
		t.Fatalf("released projection name = %q", record.View.Name)
	}
}

// Two principals claiming one addressable identity are one row with two
// competing roots. The canonical root is decided by coordinate so every reader
// agrees, and the loser is retained and marked rather than dropped.
func TestSavedViewRootCollisionIsDeterministic(t *testing.T) {
	scenario := newSavedViewScenario(t)
	first := scenario.view(t, scenario.ownerPub, protocol.ViewScopeRepository, "shared", "")
	second := scenario.view(t, scenario.rivalPub, protocol.ViewScopeRepository, "shared", "")
	firstEvent, err := nostrig.BuildSavedViewEntityEvent(first, scenario.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := firstEvent.Sign(scenario.owner); err != nil {
		t.Fatal(err)
	}
	secondEvent, err := nostrig.BuildSavedViewEntityEvent(second, scenario.at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := secondEvent.Sign(scenario.rival); err != nil {
		t.Fatal(err)
	}
	winner := first.ViewCoordinate
	if second.ViewCoordinate < winner {
		winner = second.ViewCoordinate
	}

	for _, order := range [][]*gonostr.Event{{firstEvent, secondEvent}, {secondEvent, firstEvent}} {
		idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "collision.db"))
		ingestRetained(t, idx, order)
		record, found := savedViewRecordFor(t, store, scenario.repository, winner)
		if !found || record.Coordinate != winner {
			t.Fatalf("canonical root = %q found=%t, want %q", record.Coordinate, found, winner)
		}
	}
}

// One principal's intent carries whole state: subscribing keeps the favorite,
// and the projection is keyed by owner so two principals never collide.
func TestViewUserIntentProjectsWholeState(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "intent.db"))
	ingestAll(t, idx, scenario.events)

	teamView := scenario.coordinate(t, scenario.ownerPub, protocol.ViewScopeTeam, scenario.team, "sprint")
	intentID, err := protocol.ViewUserIntentID(teamView)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var record indexstore.ViewUserIntentRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, e := tx.ActiveGeneration(ctx, scenario.repository)
		if e != nil {
			return e
		}
		record, found, e = tx.ViewUserIntent(ctx, indexstore.ViewUserIntentKey{
			Repository: scenario.repository, Owner: scenario.rivalPub, IntentID: intentID,
		}, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the intent is not projected")
	}
	if !record.Favorited() || !record.Subscribed() {
		t.Fatalf("intent favorite=%t subscribed=%t; a subscribe must not clear a favorite", record.Favorited(), record.Subscribed())
	}
	if record.Intent.Action != protocol.ViewIntentSubscribe {
		t.Fatalf("current intent action = %q", record.Intent.Action)
	}

	// The owner's own intent about the same view is a separate row: the `d`
	// value is shared, so only the author separates them.
	other := scenario.intent(t, scenario.ownerPub, teamView, protocol.ViewIntentFavorite, "", "")
	event, err := nostrig.BuildViewUserIntentEntityEvent(other, scenario.at.Add(20*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(scenario.owner); err != nil {
		t.Fatal(err)
	}
	ingestAll(t, idx, []*gonostr.Event{event})
	var intents []indexstore.ViewUserIntentRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, e := tx.ActiveGeneration(ctx, scenario.repository)
		if e != nil {
			return e
		}
		intents, e = tx.ListViewUserIntents(ctx, generation, indexstore.ViewUserIntentQuery{
			Repository: scenario.repository, ViewCoordinate: teamView,
		})
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if len(intents) != 2 {
		t.Fatalf("two principals produced %d intent rows", len(intents))
	}
}

// A full rebuild must re-derive view state from the same retained inputs, not
// copy the rows it replaces. The snapshot comparison includes views and intents,
// so a divergent rebuild cannot compare equal.
func TestSavedViewRebuildReproducesTheLiveProjection(t *testing.T) {
	scenario := newSavedViewScenario(t)
	scenario.build(t)
	ctx := context.Background()
	idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "rebuild.db"))
	ingestAll(t, idx, scenario.events)
	before := savedViewFingerprint(t, store, scenario.repository)

	result, err := idx.RebuildRepository(ctx, scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}
	if after := savedViewFingerprint(t, store, scenario.repository); after != before {
		t.Fatalf("rebuild changed saved view evidence:\n got %s\nwant %s", after, before)
	}
}

// Discovery has to ask for every scope at the anchor its own builder writes.
// Personal views need no round of their own: they are repository-anchored, so
// round one already carries them.
func TestSavedViewDiscoveryCoversEveryScope(t *testing.T) {
	scenario := newSavedViewScenario(t)
	repositoryRound, err := CollaborationEntityFilters(scenario.repository, RepositoryAnchoredEntities(), QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	topics := map[string]bool{}
	for _, topic := range repositoryRound.Filters[0].Tags[protocol.TagTopic] {
		topics[topic] = true
	}
	if !topics[protocol.EntitySavedView.Topic()] || !topics[protocol.EntityViewUserIntent.Topic()] {
		t.Fatalf("the repository round omits view families: %v", topics)
	}

	teamRound, err := ScopedCollaborationEntityFilters(scenario.team, TeamAnchoredEntities(), QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	teamTopics := map[string]bool{}
	for _, topic := range teamRound.Filters[0].Tags[protocol.TagTopic] {
		teamTopics[topic] = true
	}
	if !teamTopics[protocol.EntitySavedView.Topic()] {
		t.Fatal("the discovered-team round omits saved views, so a team view is fetched from nowhere")
	}
	if teamTopics[protocol.EntityViewUserIntent.Topic()] {
		t.Fatal("an intent is owner-scoped and repository-anchored; asking a team for one matches nothing")
	}
	if addresses := teamRound.Filters[0].Tags[protocol.TagAddress]; len(addresses) != 1 || addresses[0] != scenario.team {
		t.Fatalf("team round anchors at %v", addresses)
	}

	// The plan a fresh workspace can run knows only its repository, and it
	// already reaches every personal view in it.
	plan, err := EntityQueryPlan(scenario.repository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	// It runs seven repository-anchored queries: the landed shared-state round,
	// the owner-keyed notification round, the intake round, the template round,
	// the two identity rounds -- the authority, then the bindings it authorizes,
	// which are separate so relay ordering cannot decide whether a binding
	// resolves -- and the enforcement round carrying the abuse budget and the
	// retention policy, which share one set because neither is decided against
	// the other. They are separate sets on purpose -- a FilterSet's digest is its
	// cursor identity, so folding new topics into the landed set would discard
	// the resumption evidence of everything already fetched through it.
	if len(plan) != 7 || plan[0].Digest != repositoryRound.Digest {
		t.Fatalf("undiscovered plan = %d sets", len(plan))
	}
	// Discovering an organization and a team adds stable per-scope filters: the
	// organization round, the mixed team round, and the template-only team
	// round. The repository digests must not move.
	discovered, err := EntityQueryPlan(scenario.repository, EntityScopes{
		Organizations: []string{scenario.organization}, Teams: []string{scenario.team},
	}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 10 || discovered[0].Digest != repositoryRound.Digest {
		t.Fatalf("discovered plan = %d sets, and the repository digest must not move", len(discovered))
	}
}
