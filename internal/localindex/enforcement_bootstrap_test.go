package localindex

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/abusebudget"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Both tables are owner-only in internal/coordination, and that is decided
// there. Allowing them here follows the rule the rest of these bootstrap tests
// state: signer authority is proven in internal/coordination, and what is under
// test is whether the evidence ever arrives -- which no authorizer can rescue.
func (a bootstrapAuthorizer) DecideAbuseBudget(context.Context, indexer.AuthorizedEvent, protocol.AbuseBudgetV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideRetentionPolicy(context.Context, indexer.AuthorizedEvent, protocol.RetentionPolicyV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

type enforcementScenario struct {
	repository string
	owner      string
	budget     *gonostr.Event
	retention  *gonostr.Event
	events     []*gonostr.Event
}

// newEnforcementScenario publishes the two owner-signed, repository-wide tables
// that exist only so that something is refused: the abuse budget's ceilings and
// the retention policy's windows. Both are repository-anchored kind-30910
// entities with a fixed entity id, so nothing about either needs discovering.
func newEnforcementScenario(t *testing.T) *enforcementScenario {
	t.Helper()
	var owner gonostr.SecretKey
	owner[31] = 51
	ownerPub := owner.Public().Hex()

	scenario := &enforcementScenario{repository: "30617:" + ownerPub + ":manifest", owner: ownerPub}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, scenario.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerPub + ":" + policyD
	policyEvent := "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	at := time.Unix(1_700_000_000, 0).UTC()

	// A burst of one, so that the second budgeted operation is refused. A
	// ceiling that never refuses would let this test pass against a workspace
	// that never received the budget at all.
	budget, err := nostrig.BuildAbuseBudgetEntityEvent(protocol.AbuseBudgetV1{
		Schema: protocol.SchemaAbuseBudgetV1, Repository: scenario.repository,
		Policy: policy, PolicyEventID: policyEvent,
		Limits: []protocol.AbuseBudgetLimitV1{
			{Operation: protocol.AbuseOpIndexRebuild, PerHour: 1, Burst: 1},
		},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := budget.Sign(owner); err != nil {
		t.Fatal(err)
	}

	retention, err := nostrig.BuildRetentionPolicyEntityEvent(protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: scenario.repository,
		Policy: policy, PolicyEventID: policyEvent,
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 90},
		},
	}, at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := retention.Sign(owner); err != nil {
		t.Fatal(err)
	}

	scenario.budget, scenario.retention = budget, retention
	scenario.events = append(scenario.events, budget, retention)
	return scenario
}

func refreshEnforcementWorkspace(t *testing.T, scenario *enforcementScenario) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	relay := &matchingRelay{}
	relay.publish(scenario.events...)

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	report, err := Refresh(ctx, Config{
		Repository: scenario.repository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
		UpperBound: 1_700_000_100, MaxEvents: 100,
	}, Dependencies{
		Store: store, Relay: relay, Authorizer: bootstrapAuthorizer{},
		Now: func() time.Time { return time.Unix(1_700_000_200, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("refresh: %v (incomplete=%t coverage=%#v)", err, report.Incomplete, report.Coverage)
	}
	if report.Incomplete {
		t.Fatalf("refresh left the workspace incomplete: coverage=%#v", report.Coverage)
	}
	return store
}

// A signed abuse budget published on a relay must reach a workspace that syncs
// from that relay, and must then actually refuse something.
//
// This is half of nostrig-o447, and it is the same defect as nostrig-psoq one
// family over: the entity query plan simply never asked for the topic.
// internal/indexer is the only writer of this projection, the coordinator in
// internal/taskfabric only reads it for its compare-and-swap basis, and the only
// production feed into ingest is a relay scan driven by that plan -- so the
// projection could never be populated at all.
//
// It outlived identity because it fails OPEN and silent rather than loudly.
// abusebudget.Guard treats an absent budget as unlimited on purpose (inventing
// a default would refuse work nobody asked to have refused), so every ceiling
// an owner published was inert: no refusal ever fired, nothing reported a
// missing budget, and `manifest` went on doing unbounded index rebuilds and
// backups for a repository whose owner had signed a limit on exactly those.
//
// The assertion is therefore the refusal and not merely the row. Reading the
// projection back would pass against a build that stored the budget and never
// consulted it; spending past the burst is the behaviour the budget exists for.
func TestFreshWorkspaceBootstrapsTheAbuseBudgetFromTheRelay(t *testing.T) {
	ctx := context.Background()
	scenario := newEnforcementScenario(t)
	store := refreshEnforcementWorkspace(t, scenario)

	// The production source, wired exactly as cmd/manifest's workspaceAbuseGuard
	// wires it. This is the read whose permanent not-found made every ceiling
	// unenforceable.
	source := abusebudget.IndexBudgetSource{Store: store}
	budget, eventID, present, err := source.AbuseBudget(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !present {
		t.Fatal("the abuse budget published on the relay never reached the workspace, so no signed ceiling can refuse anything")
	}
	if eventID != scenario.budget.ID.Hex() {
		t.Fatalf("projected budget came from event %q, want %q", eventID, scenario.budget.ID.Hex())
	}
	limit, hasLimit := protocol.AbuseBudgetLimit(budget, protocol.AbuseOpIndexRebuild)
	if !hasLimit || limit.Burst != 1 || limit.PerHour != 1 {
		t.Fatalf("projected ceiling = %#v", limit)
	}

	now := time.Unix(1_700_000_300, 0).UTC()
	guard, err := abusebudget.NewGuard(abusebudget.Options{
		Source: source, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := guard.Check(ctx, scenario.repository, protocol.AbuseOpIndexRebuild)
	if err != nil {
		t.Fatalf("the first budgeted operation was refused: %v", err)
	}
	if !first.Enforced {
		t.Fatal("the first budgeted operation was allowed UNENFORCED, which is what an absent budget looks like: " +
			"the signed ceiling was never observed")
	}
	// The burst is one, so the second must be refused. Without the fetch this is
	// allowed forever and no operator is ever told why their budget does nothing.
	if _, err := guard.Check(ctx, scenario.repository, protocol.AbuseOpIndexRebuild); !errors.Is(err, abusebudget.ErrBudgetExceeded) {
		t.Fatalf("spending past the signed burst was allowed: err=%v", err)
	}
}

// A signed retention policy published on a relay must reach a workspace that
// syncs from that relay, or compaction can never run.
//
// The other half of nostrig-o447. This one does not fail open -- an absent
// policy means keep everything forever, which is the safe reading -- but it is
// the one thing compaction cannot proceed without, and the refusal is
// unclearable: internal/indexer's planCompaction returns ErrNoRetentionPolicy
// and internal/taskfabric's PrepareCompactionRecord returns a
// no_retention_policy conflict, and publishing the policy the owner signed
// could not fix either, because nothing ever fetched it. `manifest retention
// compact` told an operator their repository had no signed policy while the
// policy sat on the relay.
func TestFreshWorkspaceBootstrapsTheRetentionPolicyFromTheRelay(t *testing.T) {
	ctx := context.Background()
	scenario := newEnforcementScenario(t)
	store := refreshEnforcementWorkspace(t, scenario)

	// The coordinator's own read: the compare-and-swap basis behind
	// retention-policy-set, and the lookup PrepareCompactionRecord refuses on.
	record, found, err := taskfabric.IndexstoreRetentionStateRepository{Store: store}.
		LoadRetentionPolicy(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the retention policy published on the relay never reached the workspace, so the coordinator " +
			"refuses every compaction record with no_retention_policy")
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("retention policy landed but is not complete: %q", record.Completeness)
	}
	if record.EventID != scenario.retention.ID.Hex() {
		t.Fatalf("projected policy came from event %q, want %q", record.EventID, scenario.retention.ID.Hex())
	}
	window, declared := protocol.RetentionWindow(record.RetentionPolicy, protocol.RetentionFamilyTaskOperation)
	if !declared || window.RetainDays != 90 {
		t.Fatalf("projected window = %#v declared=%t", window, declared)
	}

	// And the refusal is gone where an operator meets it. A dry run over a
	// repository with no prunable history finds nothing, which is fine: what is
	// under test is that it gets as far as looking instead of refusing for want
	// of a policy that was published.
	idx, err := indexer.New(store, bootstrapAuthorizer{}, &matchingRelay{}, indexer.Options{
		MaxBackfillEvents: 100,
		Materializer:      materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.CompactRepository(ctx, scenario.repository, indexer.CompactionOptions{
		DryRun: true, Now: func() time.Time { return time.Unix(1_800_000_000, 0).UTC() },
	}); errors.Is(err, indexer.ErrNoRetentionPolicy) {
		t.Fatalf("compaction still refuses for want of a signed retention policy that is on the relay: %v", err)
	}
}

// The plan is what makes the tests above pass, so state the mechanism directly:
// a fresh workspace that knows only its repository must already select both
// signed tables, because neither family needs any discovery round.
//
// A relay matches the topic tag exactly, so this assertion is the difference
// between the events arriving and the events existing on a relay nobody asked.
func TestFreshWorkspaceEnforcementQueriesSelectTheSignedTables(t *testing.T) {
	scenario := newEnforcementScenario(t)
	plan, err := indexer.EntityQueryPlan(scenario.repository, indexer.EntityScopes{}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for index, event := range scenario.events {
		family := []string{"abuse-budget", "retention-policy"}[index]
		matched := false
		for _, set := range plan {
			for _, filter := range set.Filters {
				if filter.Matches(*event) {
					matched = true
				}
			}
		}
		if !matched {
			t.Fatalf("no query a fresh workspace can run selects the %s entity, so no relay will ever send it", family)
		}
	}
}

// The two tables share one filter set, and that is a claim about ingest rather
// than a matter of taste.
//
// The identity families are split across two sets because a binding's ingest
// decision reads the authority already in this index, so a relay answering
// newest-first would quarantine the binding unresolved and a rebuild would
// replay that decision rather than re-make it. Neither of these families is
// decided against the other, or against anything else a scan might not have
// reached: each is an independent replaceable projection whose winner is
// (created_at, event_id) over the retained revisions. So one set is correct,
// and the test that proves it is the reversal below -- if either family ever
// grows a dependency on the other, this is where it surfaces.
func TestTheEnforcementTablesDoNotDependOnRelayOrder(t *testing.T) {
	scenario := newEnforcementScenario(t)
	reversed := &enforcementScenario{
		repository: scenario.repository, owner: scenario.owner,
		budget: scenario.budget, retention: scenario.retention,
		// Newest first: the retention policy, then the budget signed before it.
		events: []*gonostr.Event{scenario.retention, scenario.budget},
	}
	store := refreshEnforcementWorkspace(t, reversed)

	ctx := context.Background()
	if _, _, present, err := (abusebudget.IndexBudgetSource{Store: store}).AbuseBudget(ctx, scenario.repository); err != nil || !present {
		t.Fatalf("the abuse budget did not survive a newest-first relay: present=%t err=%v", present, err)
	}
	if _, found, err := (taskfabric.IndexstoreRetentionStateRepository{Store: store}).
		LoadRetentionPolicy(ctx, scenario.repository); err != nil || !found {
		t.Fatalf("the retention policy did not survive a newest-first relay: found=%t err=%v", found, err)
	}
}
