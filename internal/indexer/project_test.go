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

// projectAuthorizer allows every project and health event. Signer authority is
// proven in internal/coordination; this file exercises projection, not policy.
type projectAuthorizer struct{ teamPolicyAuthorizer }

func (a *projectAuthorizer) DecideProject(context.Context, AuthorizedEvent, protocol.ProjectV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *projectAuthorizer) DecideProjectHealth(context.Context, AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (AuthorizationResult, error) {
	return a.decide()
}

type projectScenario struct {
	owner       gonostr.SecretKey
	ownerPub    string
	rival       gonostr.SecretKey
	rivalPub    string
	repository  string
	policy      string
	policyEvent string
	coordinate  string
	at          time.Time
	events      []*gonostr.Event
	rootID      string
	healthIDs   []string
}

func newProjectScenario(t *testing.T) *projectScenario {
	t.Helper()
	var owner, rival gonostr.SecretKey
	owner[31], rival[31] = 61, 62
	s := &projectScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		rival: rival, rivalPub: rival.Public().Hex(),
		policyEvent: hexKey(0xc0), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	if s.coordinate, err = protocol.ProjectCoordinate(protocol.EntityProject, s.ownerPub, s.repository, "roadmap"); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *projectScenario) project(previous, name string, rank int64) protocol.ProjectV1 {
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: s.coordinate, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		Name: name, Owner: s.ownerPub,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
		RoadmapRank:  rank,
	}
}

func (s *projectScenario) signProject(t *testing.T, payload protocol.ProjectV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildProjectEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

func (s *projectScenario) signHealth(t *testing.T, health protocol.ProjectHealth, narrative string, at time.Time, parents ...string) *gonostr.Event {
	t.Helper()
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: s.coordinate,
		ProjectEventID: s.rootID, Health: health, Narrative: narrative,
		RecordedAt: at.Unix(), PreviousFrontierDigest: protocol.FrontierDigest(sorted),
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
		Op: protocol.OpProjectHealthAppend, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		Targets: []string{s.coordinate}, Parents: sorted, Value: value,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	s.healthIDs = append(s.healthIDs, event.ID.Hex())
	return event
}

// build assembles the whole scenario: a root project, a successor, and a
// two-update health chain.
func (s *projectScenario) build(t *testing.T) {
	t.Helper()
	root := s.signProject(t, s.project("", "Roadmap", 100), s.owner, s.at)
	s.rootID = root.ID.Hex()
	s.signProject(t, s.project(s.rootID, "Roadmap 2026", 200), s.owner, s.at.Add(time.Minute))
	first := s.signHealth(t, protocol.ProjectHealthAtRisk, "integration slipped", s.at.Add(2*time.Minute))
	s.signHealth(t, protocol.ProjectHealthOffTrack, "vendor withdrew", s.at.Add(3*time.Minute), first.ID.Hex())
}

func newProjectIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &projectAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

// projectFingerprint is the deterministic evidence two ingests must agree on.
func projectFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		projects, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: repository, IncludeArchived: true})
		if err != nil {
			return err
		}
		for _, record := range projects {
			lines = append(lines, "project:"+record.Coordinate+":"+record.EventID+":"+record.ProjectionDigest+":"+string(record.Completeness))
			health, found, err := tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: record.Coordinate}, generation)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			lines = append(lines, "health:"+record.Coordinate+":"+string(health.Health)+":"+health.CurrentEventID+
				":"+health.FrontierDigest+":"+health.ProjectionDigest)
			for index, id := range health.History {
				lines = append(lines, "history:"+record.Coordinate+":"+string(rune('0'+index))+":"+id)
			}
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

// TestProjectProjectionIsPermutationIndependent is the item's acceptance
// criterion: the same revisions and health updates, ingested in any order,
// produce the same current project, the same ordered history, the same frontier
// digest, and the same projection digests.
func TestProjectProjectionIsPermutationIndependent(t *testing.T) {
	scenario := newProjectScenario(t)
	scenario.build(t)
	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "canonical.db"))
	ingestAll(t, idx, scenario.events)
	want := projectFingerprint(t, store, scenario.repository)

	for index, permutation := range permuteEvents(scenario.events) {
		other, otherStore := newProjectIndexer(t, filepath.Join(t.TempDir(), "permutation.db"))
		ingestAll(t, other, permutation)
		if got := projectFingerprint(t, otherStore, scenario.repository); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
}

// A full rebuild must re-derive project and health state from the same retained
// inputs, not copy the generation it replaces.
func TestProjectRebuildReproducesTheLiveProjection(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	scenario.build(t)
	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "rebuild.db"))
	ingestAll(t, idx, scenario.events)
	before := projectFingerprint(t, store, scenario.repository)

	result, err := idx.RebuildRepository(ctx, scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}
	if after := projectFingerprint(t, store, scenario.repository); after != before {
		t.Fatalf("rebuild changed project evidence:\n got %s\nwant %s", after, before)
	}

	// The repository snapshot is the surface a generation comparison reads, so
	// project and health rows have to be in it. Without them a rebuild that
	// re-derived a different current project could compare equal to the
	// generation it replaces.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(ctx, scenario.repository, generation)
		if err != nil {
			return err
		}
		if len(snapshot.Projects) != 1 || snapshot.Projects[0].Coordinate != scenario.coordinate {
			t.Fatalf("snapshot projects = %#v", snapshot.Projects)
		}
		if len(snapshot.ProjectHealth) != 1 || snapshot.ProjectHealth[0].Key.Project != scenario.coordinate {
			t.Fatalf("snapshot health = %#v", snapshot.ProjectHealth)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Two authors claiming one logical identity is a conflict with a deterministic
// winner, not two projects. Only the winning root's coordinate resolves, and
// the loser stays readable so a caller holding it can be told why.
func TestProjectRootCollisionKeepsOneCanonicalIdentity(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	rivalCoordinate, err := protocol.ProjectCoordinate(protocol.EntityProject, scenario.rivalPub, scenario.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	ownerRoot := scenario.project("", "Owner roadmap", 100)
	rivalRoot := ownerRoot
	rivalRoot.ProjectCoordinate = rivalCoordinate
	rivalRoot.Owner = scenario.rivalPub

	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "collision.db"))
	ownerEvent := scenario.signProject(t, ownerRoot, scenario.owner, scenario.at)
	rivalEvent := scenario.signProject(t, rivalRoot, scenario.rival, scenario.at.Add(time.Minute))
	ingestAll(t, idx, []*gonostr.Event{ownerEvent, rivalEvent})

	winner := ownerRoot.ProjectCoordinate
	loser := rivalCoordinate
	if loser < winner {
		winner, loser = loser, winner
	}
	key, err := indexstore.ProjectKeyForCoordinate(winner)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		current, found, err := tx.Project(ctx, key, generation)
		if err != nil || !found {
			t.Fatalf("winner=%#v found=%t err=%v", current, found, err)
		}
		if current.Coordinate != winner {
			t.Fatalf("canonical coordinate = %s, want %s", current.Coordinate, winner)
		}
		// Both roots are retained; the losing one is qualified rather than gone.
		revisions, err := tx.ListProjectRevisions(ctx, generation, indexstore.ProjectQuery{
			Repository: scenario.repository, IncludeArchived: true,
		})
		if err != nil || len(revisions) != 2 {
			t.Fatalf("revisions=%#v err=%v", revisions, err)
		}
		for _, revision := range revisions {
			if revision.Coordinate != loser {
				continue
			}
			if revision.Reason != indexstore.ReasonProjectIdentityConflict {
				t.Fatalf("losing root reason = %q, want %q", revision.Reason, indexstore.ReasonProjectIdentityConflict)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A project entity is now projected rather than quarantined. Before the
// projection landed, an ingested project was retained as unresolved and opened
// a coverage gap that nothing could ever close.
func TestProjectEntitiesProjectInsteadOfQuarantining(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	root := scenario.signProject(t, scenario.project("", "Roadmap", 100), scenario.owner, scenario.at)
	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "projected.db"))

	result, err := idx.Ingest(ctx, SourceEnvelope{Event: root})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestApplied || result.Disposition != indexstore.DispositionApplied {
		t.Fatalf("ingest result = %#v", result)
	}
	key, err := indexstore.ProjectKeyForCoordinate(scenario.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		record, found, err := tx.Project(ctx, key, generation)
		if err != nil || !found || record.EventID != root.ID.Hex() {
			t.Fatalf("record=%#v found=%t err=%v", record, found, err)
		}
		if record.Completeness != indexstore.CompletenessComplete {
			t.Fatalf("completeness = %q", record.Completeness)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gaps, err := idx.Coverage(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	for _, gap := range gaps.OpenGaps {
		if gap.Reason == indexstore.ReasonAuthorizationUnresolved {
			t.Fatalf("a projected project still opened an authorization gap: %#v", gap)
		}
	}
}

// A revision whose declared predecessor has not arrived is retained and left
// pending, and the predecessor's later arrival releases it.
func TestProjectSuccessorWaitsForItsPredecessor(t *testing.T) {
	ctx := context.Background()
	scenario := newProjectScenario(t)
	root := scenario.signProject(t, scenario.project("", "Roadmap", 100), scenario.owner, scenario.at)
	successor := scenario.signProject(t, scenario.project(root.ID.Hex(), "Roadmap 2026", 200), scenario.owner, scenario.at.Add(time.Minute))

	idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "pending.db"))
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: successor})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestQuarantined || result.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("orphan successor = %#v", result)
	}
	key, err := indexstore.ProjectKeyForCoordinate(scenario.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, found, err := tx.Project(ctx, key, "live-v1")
		if err != nil {
			return err
		}
		if found {
			t.Fatal("a pending successor became the current projection")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: root}); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, _, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil {
			return err
		}
		record, found, err := tx.Project(ctx, key, generation)
		if err != nil || !found {
			t.Fatalf("record=%#v found=%t err=%v", record, found, err)
		}
		if record.EventID != successor.ID.Hex() {
			t.Fatalf("current = %s, want the released successor", record.EventID)
		}
		if record.Completeness != indexstore.CompletenessComplete {
			t.Fatalf("released projection is still qualified: %q %q", record.Completeness, record.Reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
