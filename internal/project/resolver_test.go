package project

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type resolverFixture struct {
	owner       string
	repository  string
	policy      string
	policyEvent string
	coordinate  string
	rival       string
	store       indexstore.Store
	resolver    *Resolver
	generation  string
}

func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()
	ctx := context.Background()
	f := &resolverFixture{
		owner: strings.Repeat("a", 64), rival: strings.Repeat("b", 64),
		policyEvent: strings.Repeat("c", 64), generation: "live-v1",
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.coordinate, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "roadmap"); err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store = store
	if f.resolver, err = NewResolver(store); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, f.repository, f.generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *resolverFixture) project(coordinate string) protocol.ProjectV1 {
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: coordinate, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "Roadmap", Owner: f.owner,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
		RoadmapRank:  100,
	}
}

func (f *resolverFixture) writeProject(t *testing.T, coordinate, eventID string, completeness indexstore.Completeness, reason indexstore.ReasonCode) {
	t.Helper()
	ctx := context.Background()
	key, err := indexstore.ProjectKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
		Key: key, ProjectionGeneration: f.generation, Project: f.project(coordinate),
		EventID: eventID, Author: f.owner, CreatedAt: 1_700_000_000,
		Completeness: completeness, Reason: reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := uint64(0)
	if err := f.store.View(ctx, func(tx indexstore.ReadTx) error {
		current, found, e := tx.Project(ctx, key, f.generation)
		if found {
			expected = current.RowRevision
		}
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutProjectRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceProjectProjection(ctx, record, expected)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *resolverFixture) writeHealth(t *testing.T, coordinate string, health protocol.ProjectHealth, completeness indexstore.Completeness, applied ...string) {
	t.Helper()
	ctx := context.Background()
	current := ""
	if len(applied) > 0 {
		current = applied[len(applied)-1]
	}
	record, err := indexstore.CanonicalProjectHealthProjectionRecord(indexstore.ProjectHealthProjectionRecord{
		Key:                  indexstore.ProjectHealthKey{Repository: f.repository, Project: coordinate},
		ProjectionGeneration: f.generation,
		Seed:                 protocol.ProjectHealthOnTrack, Health: health, CurrentEventID: current,
		Frontier: applied[len(applied)-1:], AppliedEventIDs: applied, History: applied,
		Completeness: completeness,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := uint64(0)
	if err := f.store.View(ctx, func(tx indexstore.ReadTx) error {
		current, found, e := tx.ProjectHealth(ctx, record.Key, f.generation)
		if found {
			expected = current.RowRevision
		}
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceProjectHealthProjection(ctx, record, expected)
		return e
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *resolverFixture) request(coordinate string, requireComplete bool) ResolutionRequest {
	return ResolutionRequest{Repository: f.repository, Coordinate: coordinate, RequireComplete: requireComplete}
}

// A resolved project reports the effective health, which is the fold's winner
// when one exists and the entity's signed seed otherwise.
func TestResolveCurrentReportsProjectAndEffectiveHealth(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	eventID := strings.Repeat("1", 64)
	f.writeProject(t, f.coordinate, eventID, indexstore.CompletenessComplete, "")

	decision, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, true))
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found || decision.EventID != eventID {
		t.Fatalf("decision = %#v", decision)
	}
	if decision.Health != protocol.ProjectHealthOnTrack {
		t.Fatalf("health = %q, want the signed seed", decision.Health)
	}
	if !decision.Complete() {
		t.Fatalf("evidence = %#v", decision.Evidence)
	}

	f.writeHealth(t, f.coordinate, protocol.ProjectHealthOffTrack, indexstore.CompletenessComplete, strings.Repeat("2", 64))
	withHealth, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, true))
	if err != nil {
		t.Fatal(err)
	}
	if withHealth.Health != protocol.ProjectHealthOffTrack {
		t.Fatalf("health = %q, want the fold winner", withHealth.Health)
	}
}

// Absent, incomplete, and conflicted are three different answers and are never
// collapsed into one another.
func TestResolveCurrentDistinguishesAbsentIncompleteAndConflicted(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)

	absent, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, true))
	if err != nil {
		t.Fatal(err)
	}
	if absent.Resolution != indexstore.AuthorizationDenied || absent.Evidence.Reason != ReasonProjectAbsent {
		t.Fatalf("absent = %#v", absent)
	}

	// Incomplete record evidence is unresolved for a caller that demanded
	// settled evidence, and readable for one that did not.
	eventID := strings.Repeat("1", 64)
	f.writeProject(t, f.coordinate, eventID, indexstore.CompletenessPendingParents, indexstore.ReasonMissingParent)
	strict, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, true))
	if err != nil {
		t.Fatal(err)
	}
	if strict.Resolution != indexstore.AuthorizationUnresolved || strict.Evidence.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("strict = %#v", strict)
	}
	relaxed, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, false))
	if err != nil {
		t.Fatal(err)
	}
	if relaxed.Resolution != indexstore.AuthorizationAllowed || !relaxed.Found {
		t.Fatalf("relaxed = %#v", relaxed)
	}

	// Incomplete health also qualifies the answer, even when the record itself
	// is settled: an unsettled fold has no authoritative winner.
	f.writeProject(t, f.coordinate, eventID, indexstore.CompletenessComplete, "")
	f.writeHealth(t, f.coordinate, protocol.ProjectHealthAtRisk, indexstore.CompletenessPendingParents, strings.Repeat("2", 64))
	qualified, err := f.resolver.ResolveCurrent(ctx, f.request(f.coordinate, true))
	if err != nil {
		t.Fatal(err)
	}
	if qualified.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("qualified health did not qualify the decision: %#v", qualified)
	}

	// A coordinate whose identity is projected under another root resolves as a
	// conflict, not as absent: the caller holds a real project that is not the
	// canonical one.
	rival, err := protocol.ProjectCoordinate(protocol.EntityProject, f.rival, f.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	conflicted, err := f.resolver.ResolveCurrent(ctx, f.request(rival, false))
	if err != nil {
		t.Fatal(err)
	}
	if conflicted.Resolution != indexstore.AuthorizationUnresolved || conflicted.Evidence.Reason != ReasonProjectIdentityConflict {
		t.Fatalf("conflicted = %#v", conflicted)
	}
}

// An exact revision lookup answers from retained evidence, and a revision this
// workspace never retained is reported as unknown rather than absent.
func TestResolveRevisionReadsRetainedEvidence(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	eventID := strings.Repeat("1", 64)
	f.writeProject(t, f.coordinate, eventID, indexstore.CompletenessComplete, "")

	request := f.request(f.coordinate, true)
	request.EventID = eventID
	decision, err := f.resolver.ResolveRevision(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.EventID != eventID {
		t.Fatalf("decision = %#v", decision)
	}

	request.EventID = strings.Repeat("f", 64)
	missing, err := f.resolver.ResolveRevision(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if missing.Resolution != indexstore.AuthorizationDenied || missing.Evidence.Reason != ReasonProjectRevisionUnknown {
		t.Fatalf("missing = %#v", missing)
	}

	if _, err := f.resolver.ResolveRevision(ctx, f.request(f.coordinate, true)); err == nil {
		t.Fatal("a revision lookup without an event id was accepted")
	}
}

// A repository with no projection generation has answered nothing, which is not
// the same as answering that the project does not exist.
func TestResolveCurrentReportsAnUnindexedRepository(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	other := "30617:" + f.rival + ":other"
	coordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, f.rival, other, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	decision, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: other, Coordinate: coordinate, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Evidence.Reason != indexstore.ReasonProjectionUnavailable {
		t.Fatalf("decision = %#v", decision)
	}
}

// A health listing is returned in the fold's causal order, not the store's
// chronological one, so two readers of one generation see one sequence.
func TestListHealthUsesTheFoldsCausalOrder(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	first, second := strings.Repeat("1", 64), strings.Repeat("2", 64)
	f.writeProject(t, f.coordinate, strings.Repeat("9", 64), indexstore.CompletenessComplete, "")

	// The causally later update carries the older timestamp, so a chronological
	// listing would invert the two.
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, spec := range []struct {
			id        string
			createdAt int64
			parents   []string
		}{
			{first, 1_700_000_200, nil},
			{second, 1_700_000_100, []string{first}},
		} {
			record, err := indexstore.CanonicalProjectHealthRecord(indexstore.ProjectHealthRecord{
				Repository: f.repository, ProjectionGeneration: f.generation, EventID: spec.id,
				Project: f.coordinate, ProjectEventID: strings.Repeat("9", 64), Author: f.owner,
				CreatedAt: spec.createdAt, Health: protocol.ProjectHealthAtRisk, Narrative: "note",
				Parents: spec.parents, PreviousFrontierDigest: protocol.FrontierDigest(spec.parents),
				Disposition: indexstore.DispositionApplied,
			})
			if err != nil {
				return err
			}
			if err := tx.PutProjectHealthUpdate(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.writeHealth(t, f.coordinate, protocol.ProjectHealthAtRisk, indexstore.CompletenessComplete, first, second)

	updates, projection, err := f.resolver.ListHealth(ctx, f.request(f.coordinate, false))
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates[0].EventID != first || updates[1].EventID != second {
		t.Fatalf("updates = %v, want the fold's history order", []string{updates[0].EventID, updates[1].EventID})
	}
	if projection.CurrentEventID != second {
		t.Fatalf("projection = %#v", projection)
	}
}

// A listing answers in roadmap order and excludes archived projects unless the
// caller admits them.
func TestListReturnsProjectedProjects(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	f.writeProject(t, f.coordinate, strings.Repeat("1", 64), indexstore.CompletenessComplete, "")

	records, err := f.resolver.List(ctx, indexstore.ProjectQuery{Repository: f.repository})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Coordinate != f.coordinate {
		t.Fatalf("records = %#v", records)
	}
	empty, err := f.resolver.List(ctx, indexstore.ProjectQuery{Repository: "30617:" + f.rival + ":other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("an unindexed repository listed %d projects", len(empty))
	}
}
