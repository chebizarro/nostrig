package acceptance

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// projectAcceptanceAuthorizer allows every project-family event. Who may write
// is proven cell by cell in internal/coordination; this file proves the whole
// pipeline carries a project from a signed event to an authoritative read.
type projectAcceptanceAuthorizer struct{}

func (projectAcceptanceAuthorizer) decision() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}
}

func (a projectAcceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}
func (a projectAcceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}
func (a projectAcceptanceAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}
func (a projectAcceptanceAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}

type projectAcceptance struct {
	t           *testing.T
	ctx         context.Context
	owner       gonostr.SecretKey
	ownerPub    string
	repository  string
	policy      string
	policyEvent string
	store       indexstore.Store
	indexer     *indexer.Indexer
	preparer    *taskfabric.ProjectMutationPreparer
	health      *taskfabric.ProjectHealthMutationPreparer
	membership  *taskfabric.ProjectMembershipPreparer
	resolver    *project.Resolver
	graph       project.SnapshotSource
	at          time.Time
}

func newProjectAcceptance(t *testing.T) *projectAcceptance {
	t.Helper()
	ctx := context.Background()
	var owner gonostr.SecretKey
	owner[31] = 77
	a := &projectAcceptance{
		t: t, ctx: ctx, owner: owner, ownerPub: owner.Public().Hex(),
		policyEvent: "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0",
		at:          time.Unix(1_700_000_000, 0).UTC(),
	}
	a.repository = "30617:" + a.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, a.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	a.policy = "30910:" + a.ownerPub + ":" + policyD

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	a.store = store
	if a.indexer, err = indexer.New(store, projectAcceptanceAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "acceptance"},
	}); err != nil {
		t.Fatal(err)
	}
	// The same preparers and readers the dispatch surface wires, so the
	// pipeline under test is the deployed one rather than a rehearsal of it.
	state := taskfabric.IndexstoreProjectStateRepository{Store: store}
	a.preparer = &taskfabric.ProjectMutationPreparer{State: state}
	a.health = &taskfabric.ProjectHealthMutationPreparer{
		Projects: state, Health: taskfabric.IndexstoreProjectHealthStateRepository{Store: store},
	}
	a.membership = &taskfabric.ProjectMembershipPreparer{State: state}
	if a.resolver, err = project.NewResolver(store); err != nil {
		t.Fatal(err)
	}
	a.graph = project.IndexStoreSnapshotSource{Store: store}
	return a
}

func (a *projectAcceptance) coordinate(variant protocol.ProjectVariant, id string) string {
	a.t.Helper()
	entityType, _ := variant.EntityType()
	coordinate, err := protocol.ProjectCoordinate(entityType, a.ownerPub, a.repository, id)
	if err != nil {
		a.t.Fatal(err)
	}
	return coordinate
}

func (a *projectAcceptance) project(variant protocol.ProjectVariant, id, parent, previous string, rank int64) protocol.ProjectV1 {
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
		ProjectCoordinate: a.coordinate(variant, id), Repository: a.repository,
		Policy: a.policy, PolicyEventID: a.policyEvent, PreviousEventID: previous,
		Name: "Project " + id, Owner: a.ownerPub,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		Parent:       parent,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive},
		RoadmapRank:  rank,
	}
}

// publish runs one project through the real preparer and then the real indexer,
// so nothing reaches a projection that the publication path would have refused.
func (a *projectAcceptance) publish(payload protocol.ProjectV1, expected string, at time.Time, mode string) *gonostr.Event {
	a.t.Helper()
	event, err := nip34.BuildProjectEntityEvent(payload, at)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := event.Sign(a.owner); err != nil {
		a.t.Fatal(err)
	}
	request := taskfabric.ProjectEntityPublishRequest{
		Repository: a.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: "command-" + event.ID.Hex()[:8], CommandSigner: a.ownerPub,
	}
	var bundle *taskfabric.MutationBundle
	switch mode {
	case "create":
		bundle, err = a.preparer.PrepareProjectCreate(a.ctx, request)
	case "update":
		bundle, err = a.preparer.PrepareProjectUpdate(a.ctx, request)
	default:
		bundle, err = a.preparer.PrepareProjectArchive(a.ctx, request)
	}
	if err != nil {
		a.t.Fatalf("%s %s: %v", mode, payload.ID, err)
	}
	// The bundle must carry the caller's exact bytes; publishing anything else
	// would mean the projection describes an event no relay ever saw.
	if bundle.EntityEvent.ID != event.ID || bundle.EntityEvent.Sig != event.Sig {
		a.t.Fatalf("%s bundle did not carry the signed event", mode)
	}
	result, err := a.indexer.Ingest(a.ctx, indexer.SourceEnvelope{Event: bundle.EntityEvent})
	if err != nil {
		a.t.Fatal(err)
	}
	if result.Status != indexer.IngestApplied {
		a.t.Fatalf("%s %s ingest = %q %q", mode, payload.ID, result.Status, result.Reason)
	}
	return event
}

// reportHealth signs, prepares, and ingests one health update.
func (a *projectAcceptance) reportHealth(coordinate, revision string, health protocol.ProjectHealth, at time.Time) *gonostr.Event {
	a.t.Helper()
	_, fold, err := a.resolver.ListHealth(a.ctx, project.ResolutionRequest{Repository: a.repository, Coordinate: coordinate})
	if err != nil {
		a.t.Fatal(err)
	}
	parents := append([]string(nil), fold.Frontier...)
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: coordinate,
		ProjectEventID: revision, Health: health, Narrative: "status at " + at.String(),
		RecordedAt: at.Unix(), PreviousFrontierDigest: protocol.FrontierDigest(parents),
	})
	if err != nil {
		a.t.Fatal(err)
	}
	event, err := nip34.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
		Op: protocol.OpProjectHealthAppend, Repository: a.repository,
		Policy: a.policy, PolicyEventID: a.policyEvent,
		Targets: []string{coordinate}, Parents: parents, Value: value,
	}, at)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := event.Sign(a.owner); err != nil {
		a.t.Fatal(err)
	}
	bundle, err := a.health.PrepareProjectHealthAppend(a.ctx, taskfabric.ProjectHealthPublishRequest{
		Repository: a.repository, ExpectedFrontierDigest: fold.FrontierDigest,
		SignedOperation: *event, CommandID: "health-" + event.ID.Hex()[:8],
		CommandSigner: a.ownerPub, Now: at,
	})
	if err != nil {
		a.t.Fatalf("health: %v", err)
	}
	carried := bundle.Operations[0].Event
	if carried.ID != event.ID || carried.Sig != event.Sig {
		a.t.Fatal("the health bundle did not carry the signed operation")
	}
	result, err := a.indexer.Ingest(a.ctx, indexer.SourceEnvelope{Event: &carried})
	if err != nil {
		a.t.Fatal(err)
	}
	if result.Status != indexer.IngestApplied {
		a.t.Fatalf("health ingest = %q %q", result.Status, result.Reason)
	}
	return event
}

// createTask materializes a minimal task so a membership has something real to
// attach to. A task with no title or status cannot checkpoint, and the index
// correctly reports that as a gap; the acceptance run has to create work before
// it can file it.
func (a *projectAcceptance) createTask(taskID, title string, at time.Time) {
	a.t.Helper()
	titleValue, err := json.Marshal(title)
	if err != nil {
		a.t.Fatal(err)
	}
	lifecycle, err := json.Marshal(materializer.LifecycleTransitionPayload{
		Status: "in_progress", StatusCategory: protocol.StatusStarted, Reason: "acceptance",
	})
	if err != nil {
		a.t.Fatal(err)
	}
	for index, operation := range []protocol.Operation{
		{Op: protocol.OpFieldSet, Field: "title", Value: titleValue},
		// Status is lifecycle state, not a scalar field: the materializer owns
		// the transition so a status can never be set without one.
		{Op: protocol.OpLifecycleTransition, Value: lifecycle},
	} {
		operation.Schema, operation.Domain = protocol.SchemaOperationV1, protocol.DomainTask
		operation.TaskID, operation.Repository = taskID, a.repository
		operation.Policy, operation.PolicyEventID = a.policy, a.policyEvent
		event, buildErr := nip34.BuildManifestOperationEvent(operation, at.Add(time.Duration(index)*time.Second))
		if buildErr != nil {
			a.t.Fatal(buildErr)
		}
		if err := event.Sign(a.owner); err != nil {
			a.t.Fatal(err)
		}
		result, ingestErr := a.indexer.Ingest(a.ctx, indexer.SourceEnvelope{Event: event})
		if ingestErr != nil {
			a.t.Fatal(ingestErr)
		}
		if result.Status != indexer.IngestApplied {
			a.t.Fatalf("task setup %d = %q %q", index, result.Status, result.Reason)
		}
	}
}

// addTask records one membership through the real preparer and the same task
// operation the materializer's set reducer consumes.
func (a *projectAcceptance) addTask(coordinate, taskID string, at time.Time) {
	a.t.Helper()
	delta, err := a.membership.PrepareAddTask(a.ctx, taskfabric.ProjectMembershipRequest{
		Repository: a.repository, Project: coordinate, TaskID: taskID,
	})
	if err != nil {
		a.t.Fatalf("membership: %v", err)
	}
	if len(delta.Sets) != 1 || delta.Sets[0].Field != protocol.TaskFieldProjectIDs {
		a.t.Fatalf("membership delta = %#v", delta)
	}
	value, err := json.Marshal(coordinate)
	if err != nil {
		a.t.Fatal(err)
	}
	event, err := nip34.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetAdd,
		TaskID: taskID, Repository: a.repository, Policy: a.policy, PolicyEventID: a.policyEvent,
		Field: protocol.ProjectMembershipField, ElementID: coordinate,
		Targets: []string{coordinate}, Value: value,
	}, at)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := event.Sign(a.owner); err != nil {
		a.t.Fatal(err)
	}
	result, err := a.indexer.Ingest(a.ctx, indexer.SourceEnvelope{Event: event})
	if err != nil {
		a.t.Fatal(err)
	}
	if result.Status != indexer.IngestApplied {
		a.t.Fatalf("membership ingest = %q %q", result.Status, result.Reason)
	}
}

func (a *projectAcceptance) snapshot() project.GraphSnapshot {
	a.t.Helper()
	input, err := a.graph.Snapshot(a.ctx, a.repository)
	if err != nil {
		a.t.Fatal(err)
	}
	return project.BuildGraph(input)
}

// TestProjectsAcceptanceContract is the item's end-to-end proof: a project, an
// initiative, and a milestone are created and revised, a task joins a project,
// health is reported twice, rollups and roadmap order are read with their
// evidence, and archiving is terminal.
func TestProjectsAcceptanceContract(t *testing.T) {
	a := newProjectAcceptance(t)
	roadmap := a.coordinate(protocol.ProjectVariantProject, "roadmap")
	initiative := a.coordinate(protocol.ProjectVariantInitiative, "north-star")
	milestone := a.coordinate(protocol.ProjectVariantMilestone, "beta")

	// Create the three variants. A milestone requires a parent, and its parent
	// must not itself be a milestone -- the rule the graph enforces.
	root := a.publish(a.project(protocol.ProjectVariantProject, "roadmap", "", "", 100), "", a.at, "create")
	a.publish(a.project(protocol.ProjectVariantInitiative, "north-star", "", "", 50), "", a.at, "create")
	a.publish(a.project(protocol.ProjectVariantMilestone, "beta", roadmap, "", 200), "", a.at, "create")

	// Revise the project under compare-and-swap.
	revised := a.project(protocol.ProjectVariantProject, "roadmap", initiative, root.ID.Hex(), 100)
	successor := a.publish(revised, root.ID.Hex(), a.at.Add(time.Minute), "update")

	// Membership: one task joins the project.
	a.createTask("task-1", "Ship the beta", a.at.Add(90*time.Second))
	a.addTask(roadmap, "task-1", a.at.Add(2*time.Minute))

	// Two causally chained health reports.
	a.reportHealth(roadmap, successor.ID.Hex(), protocol.ProjectHealthAtRisk, a.at.Add(3*time.Minute))
	last := a.reportHealth(roadmap, successor.ID.Hex(), protocol.ProjectHealthOffTrack, a.at.Add(4*time.Minute))

	decision, err := a.resolver.ResolveCurrent(a.ctx, project.ResolutionRequest{
		Repository: a.repository, Coordinate: roadmap, RequireComplete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.EventID != successor.ID.Hex() {
		t.Fatalf("current project = %#v", decision)
	}
	// Health is the fold's winner, not the entity's seed, once updates exist.
	if decision.Health != protocol.ProjectHealthOffTrack {
		t.Fatalf("effective health = %q", decision.Health)
	}
	updates, fold, err := a.resolver.ListHealth(a.ctx, project.ResolutionRequest{Repository: a.repository, Coordinate: roadmap})
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || fold.CurrentEventID != last.ID.Hex() {
		t.Fatalf("health history = %d fold = %#v", len(updates), fold)
	}

	// The graph is not authoritative until relay coverage is proven, which is
	// the fail-closed default a never-synced workspace deserves.
	if a.snapshot().Proof.Authoritative {
		t.Fatal("a workspace with no proven coverage produced an authoritative graph")
	}
	a.recordCoverage()
	snapshot := a.snapshot()
	if !snapshot.Proof.Authoritative {
		t.Fatalf("graph is not authoritative: %#v", snapshot.Gaps)
	}

	// The milestone is a child of the project; the project is a child of the
	// initiative. Both edges survived the variant rules.
	if children := snapshot.Children[roadmap]; len(children) != 1 || children[0] != milestone {
		t.Fatalf("project children = %v", children)
	}
	if children := snapshot.Children[initiative]; len(children) != 1 || children[0] != roadmap {
		t.Fatalf("initiative children = %v", children)
	}

	rollup := project.ComputeRollup(snapshot, initiative)
	if !rollup.Proof.Authoritative {
		t.Fatalf("rollup is not authoritative: %#v", rollup.Gaps)
	}
	// Recursive from the initiative: the project and the milestone are
	// subprojects, and the project's one task is counted once.
	if rollup.Subprojects.TotalCount != 2 || rollup.Subprojects.DirectCount != 1 {
		t.Fatalf("subproject rollup = %#v", rollup.Subprojects)
	}
	if rollup.Tasks.TotalCount != 1 || rollup.Tasks.ActionableDenominator != 1 {
		t.Fatalf("task rollup = %#v", rollup.Tasks)
	}

	roadmapResult := project.ListRoadmap(snapshot, project.RoadmapQuery{Repository: a.repository, IncludeRollup: true})
	want := []string{initiative, roadmap, milestone}
	if len(roadmapResult.Entries) != len(want) {
		t.Fatalf("roadmap = %d entries", len(roadmapResult.Entries))
	}
	for index, coordinate := range want {
		if roadmapResult.Entries[index].Coordinate != coordinate {
			t.Fatalf("roadmap[%d] = %s, want %s", index, roadmapResult.Entries[index].Coordinate, coordinate)
		}
	}
	if !roadmapResult.Proof.Authoritative {
		t.Fatalf("roadmap is not authoritative: %#v", roadmapResult.Gaps)
	}

	// Archiving is terminal: nothing may follow it.
	archivedAt := a.at.Add(5 * time.Minute).Unix()
	archivedPayload := revised
	archivedPayload.PreviousEventID = successor.ID.Hex()
	archivedPayload.ArchivedAt = &archivedAt
	archived := a.publish(archivedPayload, successor.ID.Hex(), a.at.Add(5*time.Minute), "archive")

	after := revised
	after.PreviousEventID = archived.ID.Hex()
	after.Name = "Renamed after archive"
	afterEvent, err := nip34.BuildProjectEntityEvent(after, a.at.Add(6*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := afterEvent.Sign(a.owner); err != nil {
		t.Fatal(err)
	}
	if _, err := a.preparer.PrepareProjectUpdate(a.ctx, taskfabric.ProjectEntityPublishRequest{
		Repository: a.repository, ExpectedEventID: archived.ID.Hex(), SignedEntity: *afterEvent,
		CommandID: "after-archive", CommandSigner: a.ownerPub,
	}); err == nil {
		t.Fatal("an archived project accepted a further revision")
	}
	if _, err := a.membership.PrepareAddTask(a.ctx, taskfabric.ProjectMembershipRequest{
		Repository: a.repository, Project: roadmap, TaskID: "task-2",
	}); err == nil {
		t.Fatal("an archived project accepted a membership change")
	}
	if _, _, err := a.resolver.ListHealth(a.ctx, project.ResolutionRequest{Repository: a.repository, Coordinate: roadmap}); err != nil {
		t.Fatalf("an archived project's health history stopped being readable: %v", err)
	}

	// A full rebuild re-derives identical evidence rather than copying it.
	before := a.snapshot()
	rebuild, err := a.indexer.RebuildRepository(a.ctx, a.repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatal(err)
	}
	if !rebuild.Activated {
		t.Fatalf("rebuild did not activate: %#v", rebuild)
	}
	a.recordCoverage()
	rebuilt := a.snapshot()
	if len(rebuilt.Nodes) != len(before.Nodes) {
		t.Fatalf("rebuild changed the node set: %d, want %d", len(rebuilt.Nodes), len(before.Nodes))
	}
	for coordinate, node := range before.Nodes {
		other, ok := rebuilt.Nodes[coordinate]
		if !ok || other.EventID != node.EventID || other.Health != node.Health {
			t.Fatalf("rebuild changed %s: %#v want %#v", coordinate, other, node)
		}
	}
}

// recordCoverage records settled relay coverage for the active generation. A
// graph over a workspace that never synced is correctly non-authoritative, so
// the acceptance run has to state that it did.
func (a *projectAcceptance) recordCoverage() {
	a.t.Helper()
	var generation string
	if err := a.store.View(a.ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var err error
		generation, ok, err = tx.ActiveGeneration(a.ctx, a.repository)
		if err != nil || !ok {
			a.t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		return nil
	}); err != nil {
		a.t.Fatal(err)
	}
	if err := a.store.Write(a.ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(a.ctx, indexstore.Coverage{
			Key: indexstore.CursorKey{
				Repository: a.repository, Relay: "wss://relay.example",
				Stream: indexstore.RelayStreamOperations, FilterDigest: generation,
			},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ScanGeneration: generation, ObservedAt: a.at,
		})
	}); err != nil {
		a.t.Fatal(err)
	}
}
