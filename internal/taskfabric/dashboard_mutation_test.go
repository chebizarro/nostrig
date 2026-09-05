package taskfabric

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubDashboardState struct {
	record   indexstore.DashboardRecord
	found    bool
	err      error
	revision indexstore.DashboardRecord
	list     []indexstore.DashboardRecord
}

func (s *stubDashboardState) LoadDashboard(context.Context, string, string) (indexstore.DashboardRecord, bool, error) {
	return s.record, s.found, s.err
}

func (s *stubDashboardState) LoadDashboardRevision(context.Context, string, string) (indexstore.DashboardRecord, bool, error) {
	return s.revision, s.revision.EventID != "", s.err
}

func (s *stubDashboardState) ListDashboards(context.Context, indexstore.DashboardQuery) ([]indexstore.DashboardRecord, error) {
	return s.list, s.err
}

type dashboardFixture struct {
	ownerKey    gonostr.SecretKey
	otherKey    gonostr.SecretKey
	owner       string
	other       string
	repository  string
	policy      string
	policyEvent string
	at          time.Time
	state       *stubDashboardState
	preparer    *DashboardMutationPreparer
}

func newDashboardFixture(t *testing.T) *dashboardFixture {
	t.Helper()
	var owner, other gonostr.SecretKey
	owner[31], other[31] = 63, 64
	f := &dashboardFixture{
		ownerKey: owner, otherKey: other,
		owner: owner.Public().Hex(), other: other.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubDashboardState{},
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	f.preparer = &DashboardMutationPreparer{State: f.state}
	return f
}

func (f *dashboardFixture) dashboard(t *testing.T, author, id, previous string) protocol.DashboardV1 {
	t.Helper()
	coordinate, err := protocol.DashboardCoordinate(author, protocol.ViewScopePersonal, f.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	action := protocol.DashboardActionCreate
	if previous != "" {
		action = protocol.DashboardActionUpdate
	}
	return protocol.DashboardV1{
		Schema: protocol.SchemaDashboardV1, Repository: f.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: f.repository, ID: id,
		DashboardCoordinate: coordinate, Action: action, Owner: author,
		Visibility: protocol.ViewVisibilityPersonal,
		Policy:     f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "Dashboard " + id,
		Widgets: []protocol.DashboardWidgetV1{{
			ID: "throughput", Title: "Throughput", Chart: protocol.DashboardChartLine,
			Question: protocol.DashboardQuestionV1{Kind: protocol.DashboardQuestionSeries, Measure: "throughput", Dimension: "team"},
		}},
	}
}

func (f *dashboardFixture) sign(t *testing.T, payload protocol.DashboardV1, key gonostr.SecretKey, at time.Time) gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildDashboardEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return *event
}

func (f *dashboardFixture) request(event gonostr.Event, expected string) DashboardEntityPublishRequest {
	return DashboardEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: event,
		CommandID: strings.Repeat("a", 64), CommandSigner: event.PubKey.Hex(),
	}
}

func (f *dashboardFixture) project(t *testing.T, payload protocol.DashboardV1, event gonostr.Event) {
	t.Helper()
	key, err := indexstore.DashboardKeyForCoordinate(payload.DashboardCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalDashboardRecord(indexstore.DashboardRecord{
		Key: key, ProjectionGeneration: "gen-1", Dashboard: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.record, f.state.found = record, true
}

func TestDashboardCreateRefusesAnExistingIdentity(t *testing.T) {
	ctx := context.Background()
	f := newDashboardFixture(t)
	payload := f.dashboard(t, f.owner, "delivery", "")
	event := f.sign(t, payload, f.ownerKey, f.at)
	f.project(t, payload, event)

	duplicate := f.sign(t, payload, f.ownerKey, f.at.Add(time.Minute))
	_, err := f.preparer.PrepareDashboardCreate(ctx, f.request(duplicate, ""))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != DashboardConflictAlreadyExists {
		t.Fatalf("err=%v", err)
	}
	// An exact resubmission of the projected revision is idempotent.
	bundle, err := f.preparer.PrepareDashboardCreate(ctx, f.request(event, ""))
	if err != nil || !bundle.Unchanged {
		t.Fatalf("retried create bundle=%+v err=%v", bundle, err)
	}
}

func TestDashboardUpdateEnforcesCAS(t *testing.T) {
	ctx := context.Background()
	f := newDashboardFixture(t)
	current := f.dashboard(t, f.owner, "delivery", "")
	currentEvent := f.sign(t, current, f.ownerKey, f.at)
	f.project(t, current, currentEvent)

	successor := f.dashboard(t, f.owner, "delivery", currentEvent.ID.Hex())
	successorEvent := f.sign(t, successor, f.ownerKey, f.at.Add(time.Minute))

	// A stale expected revision is a conflict, never a rebase.
	_, err := f.preparer.PrepareDashboardUpdate(ctx, f.request(successorEvent, strings.Repeat("e", 64)))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != DashboardConflictStaleProjection {
		t.Fatalf("stale expected err=%v", err)
	}
	bundle, err := f.preparer.PrepareDashboardUpdate(ctx, f.request(successorEvent, currentEvent.ID.Hex()))
	if err != nil || bundle == nil || bundle.EntityEvent == nil || bundle.ResourceKind != ResourceKindDashboard {
		t.Fatalf("bundle=%+v err=%v", bundle, err)
	}

	// A tombstone is terminal.
	tombstone := current
	tombstone.Action, tombstone.Widgets, tombstone.PreviousEventID = protocol.DashboardActionDelete, nil, currentEvent.ID.Hex()
	tombstoneEvent := f.sign(t, tombstone, f.ownerKey, f.at.Add(2*time.Minute))
	f.project(t, tombstone, tombstoneEvent)
	late := f.dashboard(t, f.owner, "delivery", tombstoneEvent.ID.Hex())
	lateEvent := f.sign(t, late, f.ownerKey, f.at.Add(3*time.Minute))
	_, err = f.preparer.PrepareDashboardUpdate(ctx, f.request(lateEvent, tombstoneEvent.ID.Hex()))
	if !errors.As(err, &conflict) || conflict.Reason != DashboardConflictDeleted {
		t.Fatalf("post-delete err=%v", err)
	}
}

// The dashboard family executes through OrderedBundlePublisher in production,
// so its bundles must enter the staged outbox through the real
// ReliablePublisher — the fake-publisher blindness nostrig-ufo closed must
// not reopen for a new family.
func TestDashboardEntitiesEnterTheStagedOutbox(t *testing.T) {
	ctx := context.Background()
	f := newDashboardFixture(t)
	payload := f.dashboard(t, f.owner, "delivery", "")
	event := f.sign(t, payload, f.ownerKey, f.at)
	bundle, err := f.preparer.PrepareDashboardCreate(ctx, f.request(event, ""))
	if err != nil {
		t.Fatal(err)
	}
	publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
	defer publisher.Close()
	enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
}

// A personal dashboard is invisible to everyone but its owner: a listing
// filters before it returns, and a read reports absent rather than denied, so
// even the existence of somebody else's dashboard is not disclosed.
func TestDashboardVisibilityHidesOtherPrincipalsPersonalDashboards(t *testing.T) {
	ctx := context.Background()
	f := newDashboardFixture(t)
	payload := f.dashboard(t, f.owner, "delivery", "")
	event := f.sign(t, payload, f.ownerKey, f.at)
	f.project(t, payload, event)
	f.state.list = []indexstore.DashboardRecord{f.state.record}

	handler := &Handler{Dashboards: f.state}
	descriptor, ok := methodDescriptor("dashboard/list")
	if !ok {
		t.Fatal("dashboard/list is not registered")
	}
	params := map[string]any{"repo_addr": f.repository}

	owned, err := handler.dispatchDashboardQuery(ctx, descriptor, params, f.owner, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if len(owned.(DashboardListResult).Dashboards) != 1 {
		t.Fatalf("owner listing=%+v", owned)
	}
	foreign, err := handler.dispatchDashboardQuery(ctx, descriptor, params, f.other, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if len(foreign.(DashboardListResult).Dashboards) != 0 {
		t.Fatalf("a stranger enumerated another principal's personal dashboards: %+v", foreign)
	}

	getDescriptor, ok := methodDescriptor("dashboard/get")
	if !ok {
		t.Fatal("dashboard/get is not registered")
	}
	getParams := map[string]any{"repo_addr": f.repository, "dashboard": payload.DashboardCoordinate}
	read, err := handler.dispatchDashboardQuery(ctx, getDescriptor, getParams, f.other, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if result := read.(DashboardReadResult); result.Found || result.Dashboard != nil {
		t.Fatalf("a stranger read another principal's personal dashboard: %+v", result)
	}
}
