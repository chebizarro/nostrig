package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubProjectState struct {
	revision project.Revision
	found    bool
	err      error
	list     []project.Revision
}

func (s *stubProjectState) LoadProject(context.Context, string, string) (project.Revision, bool, error) {
	return s.revision, s.found, s.err
}

func (s *stubProjectState) ListProjects(context.Context, project.ListQuery) ([]project.Revision, error) {
	return s.list, s.err
}

type projectFixture struct {
	ownerKey    gonostr.SecretKey
	leadKey     gonostr.SecretKey
	owner       string
	lead        string
	repository  string
	policy      string
	policyEvent string
	coordinate  string
	initiative  string
	at          time.Time
	state       *stubProjectState
	preparer    *ProjectMutationPreparer
}

func newProjectMutationFixture(t *testing.T) *projectFixture {
	t.Helper()
	var owner, lead gonostr.SecretKey
	owner[31], lead[31] = 41, 42
	f := &projectFixture{
		ownerKey: owner, leadKey: lead,
		owner: owner.Public().Hex(), lead: lead.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubProjectState{},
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
	if f.initiative, err = protocol.ProjectCoordinate(protocol.EntityInitiative, f.owner, f.repository, "north-star"); err != nil {
		t.Fatal(err)
	}
	f.preparer = &ProjectMutationPreparer{State: f.state}
	return f
}

func (f *projectFixture) payload() protocol.ProjectV1 {
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: f.coordinate, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "Roadmap", Owner: f.owner,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
		RoadmapRank:  100,
	}
}

// signed builds and signs one project entity event with the given key.
func (f *projectFixture) signed(t *testing.T, payload protocol.ProjectV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildProjectEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *projectFixture) request(event *gonostr.Event, expected string) ProjectEntityPublishRequest {
	return ProjectEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: "command-1", CommandSigner: event.PubKey.Hex(),
	}
}

// project returns a projected current revision of the given event.
func (f *projectFixture) project(event *gonostr.Event, payload protocol.ProjectV1) project.Revision {
	return project.Revision{
		Key:       project.Key{Repository: f.repository, Coordinate: payload.ProjectCoordinate},
		EventID:   event.ID.Hex(),
		Author:    event.PubKey.Hex(),
		CreatedAt: int64(event.CreatedAt),
		Project:   payload, Completeness: indexstore.CompletenessComplete,
	}
}

func conflictReason(t *testing.T, err error) string {
	t.Helper()
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error %v is not a conflict", err)
	}
	return conflict.Reason
}

// This is the item's acceptance criterion: two independently signed successors
// for one stable coordinate pass CAS preparation without their bytes changing,
// while a stale expectation is refused.
func TestProjectSuccessorsPreserveSignedBytesUnderCAS(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)

	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)
	bundle, err := f.preparer.PrepareProjectCreate(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindProject || bundle.ResourceID != f.coordinate || bundle.Unchanged {
		t.Fatalf("bundle = %#v", bundle)
	}
	if bundle.EntityEvent.ID != rootEvent.ID || bundle.EntityEvent.Sig != rootEvent.Sig ||
		bundle.EntityEvent.Content != rootEvent.Content {
		t.Fatal("the create bundle did not carry the caller's exact bytes")
	}
	f.state.revision, f.state.found = f.project(rootEvent, root), true

	// A successor signed by a different authorized key keeps the stable
	// coordinate, which is the whole point of carrying it in the payload.
	successor := root
	successor.Name = "Roadmap 2026"
	successor.Lead = f.lead
	successor.PreviousEventID = rootEvent.ID.Hex()
	successorEvent := f.signed(t, successor, f.leadKey, f.at.Add(time.Minute))
	if successorEvent.PubKey.Hex() == rootEvent.PubKey.Hex() {
		t.Fatal("the successor was signed by the root author")
	}
	updated, err := f.preparer.PrepareProjectUpdate(ctx, f.request(successorEvent, rootEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if updated.ResourceID != f.coordinate || updated.Unchanged {
		t.Fatalf("update bundle = %#v", updated)
	}
	if updated.EntityEvent.Sig != successorEvent.Sig || updated.EntityEvent.Content != successorEvent.Content {
		t.Fatal("the update bundle did not carry the caller's exact bytes")
	}

	// Resubmitting the projected revision is idempotent, not a conflict.
	f.state.revision = f.project(successorEvent, successor)
	repeat, err := f.preparer.PrepareProjectUpdate(ctx, f.request(successorEvent, rootEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if !repeat.Unchanged {
		t.Fatal("an exact resubmission was not reported as unchanged")
	}

	// A stale expectation is refused with a stable reason.
	stale := successor
	stale.Name = "Roadmap 2027"
	stale.PreviousEventID = rootEvent.ID.Hex()
	staleEvent := f.signed(t, stale, f.ownerKey, f.at.Add(2*time.Minute))
	_, err = f.preparer.PrepareProjectUpdate(ctx, f.request(staleEvent, rootEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictStaleProjection {
		t.Fatalf("stale expectation reason = %q", reason)
	}
}

func TestProjectCreateRefusesForeignRootsAndDuplicates(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	root := f.payload()

	// The root revision fixes the coordinate, so a signer cannot claim another
	// author's root: that would attach a new lineage to an identity it does not
	// own, and every task naming the coordinate would follow it.
	foreignRoot := f.signed(t, root, f.leadKey, f.at)
	if _, err := f.preparer.PrepareProjectCreate(ctx, f.request(foreignRoot, "")); err == nil {
		t.Fatal("a create claimed another author's root coordinate")
	}

	withPrevious := root
	withPrevious.PreviousEventID = strings.Repeat("e", 64)
	previousEvent := f.signed(t, withPrevious, f.ownerKey, f.at)
	_, err := f.preparer.PrepareProjectCreate(ctx, f.request(previousEvent, ""))
	if reason := conflictReason(t, err); reason != ProjectConflictUnknownPreviousRevision {
		t.Fatalf("unverifiable lineage reason = %q", reason)
	}

	rootEvent := f.signed(t, root, f.ownerKey, f.at)
	if _, err := f.preparer.PrepareProjectCreate(ctx, f.request(rootEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("a create carried a compare-and-swap token")
	}

	f.state.revision, f.state.found = f.project(rootEvent, root), true
	duplicate := root
	duplicate.Name = "Second root"
	duplicateEvent := f.signed(t, duplicate, f.ownerKey, f.at.Add(time.Minute))
	_, err = f.preparer.PrepareProjectCreate(ctx, f.request(duplicateEvent, ""))
	if reason := conflictReason(t, err); reason != ProjectConflictAlreadyExists {
		t.Fatalf("duplicate create reason = %q", reason)
	}
}

func TestProjectUpdateRefusesStaleLineageTimestampAndAbsence(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)

	// An update naming a project the workspace has never projected is absent,
	// not stale: the caller is asking to replace nothing.
	successor := root
	successor.Name = "Roadmap 2026"
	successor.PreviousEventID = rootEvent.ID.Hex()
	successorEvent := f.signed(t, successor, f.ownerKey, f.at.Add(time.Minute))
	_, err := f.preparer.PrepareProjectUpdate(ctx, f.request(successorEvent, rootEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictAbsent {
		t.Fatalf("absent project reason = %q", reason)
	}

	f.state.revision, f.state.found = f.project(rootEvent, root), true

	// The payload's lineage claim and the caller's expectation are separate
	// statements, and both must name the projected revision.
	badLineage := successor
	badLineage.PreviousEventID = strings.Repeat("e", 64)
	badLineageEvent := f.signed(t, badLineage, f.ownerKey, f.at.Add(time.Minute))
	_, err = f.preparer.PrepareProjectUpdate(ctx, f.request(badLineageEvent, rootEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictStaleRevision {
		t.Fatalf("stale lineage reason = %q", reason)
	}

	// A revision stamped at or before the one it replaces would never win the
	// replaceable-event comparison, so publishing it would report success for a
	// change no reader will ever see.
	backdated := f.signed(t, successor, f.ownerKey, f.at)
	_, err = f.preparer.PrepareProjectUpdate(ctx, f.request(backdated, rootEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictStaleTimestamp {
		t.Fatalf("stale timestamp reason = %q", reason)
	}

	// Identity is immutable across a succession.
	renamedID := successor
	renamedID.ID = "other"
	if coordinate, coordErr := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "other"); coordErr == nil {
		renamedID.ProjectCoordinate = coordinate
	} else {
		t.Fatal(coordErr)
	}
	renamedEvent := f.signed(t, renamedID, f.ownerKey, f.at.Add(time.Minute))
	if _, err := f.preparer.PrepareProjectUpdate(ctx, f.request(renamedEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("an update moved the project to another coordinate")
	}
}

func TestProjectArchiveIsTerminalAndMustActuallyArchive(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)
	f.state.revision, f.state.found = f.project(rootEvent, root), true

	// An archive command must submit an entity that actually archives; otherwise
	// the owner-only narrowing would be applied to an ordinary content edit.
	notArchiving := root
	notArchiving.Name = "Roadmap 2026"
	notArchiving.PreviousEventID = rootEvent.ID.Hex()
	notArchivingEvent := f.signed(t, notArchiving, f.ownerKey, f.at.Add(time.Minute))
	_, err := f.preparer.PrepareProjectArchive(ctx, f.request(notArchivingEvent, rootEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictNotArchiving {
		t.Fatalf("non-archiving archive reason = %q", reason)
	}

	archivedAt := f.at.Add(time.Minute).Unix()
	archived := root
	archived.ArchivedAt = &archivedAt
	archived.PreviousEventID = rootEvent.ID.Hex()
	archivedEvent := f.signed(t, archived, f.ownerKey, f.at.Add(time.Minute))
	bundle, err := f.preparer.PrepareProjectArchive(ctx, f.request(archivedEvent, rootEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceID != f.coordinate {
		t.Fatalf("archive bundle = %#v", bundle)
	}

	// Archiving is terminal: no later revision of any kind is admitted, and an
	// attempted unarchive is refused for the same reason.
	f.state.revision = f.project(archivedEvent, archived)
	unarchive := root
	unarchive.PreviousEventID = archivedEvent.ID.Hex()
	unarchiveEvent := f.signed(t, unarchive, f.ownerKey, f.at.Add(2*time.Minute))
	_, err = f.preparer.PrepareProjectUpdate(ctx, f.request(unarchiveEvent, archivedEvent.ID.Hex()))
	if reason := conflictReason(t, err); reason != ProjectConflictArchived {
		t.Fatalf("unarchive reason = %q", reason)
	}
}

func TestProjectPreparerRefusesUnsignedMismatchedAndForeignEntities(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)

	unsigned, err := nostrig.BuildProjectEntityEvent(root, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.preparer.PrepareProjectCreate(ctx, f.request(unsigned, "")); err == nil {
		t.Fatal("an unsigned project entity was accepted")
	}

	tampered := *rootEvent
	tampered.Content = strings.Replace(tampered.Content, "Roadmap", "Tampered", 1)
	if _, err := f.preparer.PrepareProjectCreate(ctx, f.request(&tampered, "")); err == nil {
		t.Fatal("a tampered project entity was accepted")
	}

	mismatchedSigner := f.request(rootEvent, "")
	mismatchedSigner.CommandSigner = f.lead
	if _, err := f.preparer.PrepareProjectCreate(ctx, mismatchedSigner); err == nil {
		t.Fatal("a command signed by someone other than the entity signer was accepted")
	}

	foreignRepository := f.request(rootEvent, "")
	foreignRepository.Repository = "30617:" + f.owner + ":other"
	if _, err := f.preparer.PrepareProjectCreate(ctx, foreignRepository); err == nil {
		t.Fatal("a project was published into a repository it does not name")
	}

	noCommand := f.request(rootEvent, "")
	noCommand.CommandID = ""
	if _, err := f.preparer.PrepareProjectCreate(ctx, noCommand); err == nil {
		t.Fatal("a command without an ID was accepted")
	}

	empty := &ProjectMutationPreparer{}
	if _, err := empty.PrepareProjectCreate(ctx, f.request(rootEvent, "")); err == nil {
		t.Fatal("a preparer with no state prepared a mutation")
	}
}

// An initiative command must carry an initiative and a project command must not.
// Without this the two method scopes would be interchangeable at the wire, and a
// grant naming only one of them would authorize both.
func TestProjectMethodAndEntityVariantMustAgree(t *testing.T) {
	for _, agreement := range []struct {
		method     string
		entityType protocol.EntityType
		wantErr    bool
	}{
		{"project/create", protocol.EntityProject, false},
		{"project/update", protocol.EntityInitiative, true},
		{"initiative/create", protocol.EntityInitiative, false},
		{"initiative/update", protocol.EntityProject, true},
	} {
		err := requireProjectMethodVariant(agreement.method, agreement.entityType)
		if (err != nil) != agreement.wantErr {
			t.Fatalf("%s with %s: err=%v", agreement.method, agreement.entityType, err)
		}
	}
}

// The command result is deterministic evidence a client parses, so its shape is
// pinned rather than left to whatever the payload happened to contain.
func TestProjectCommandResultIsDeterministic(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)
	bundle, err := f.preparer.PrepareProjectCreate(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(bundle.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"repository": f.repository, "coordinate": f.coordinate, "variant": "project",
		"id": "roadmap", "entity_event_id": rootEvent.ID.Hex(), "operation": "create",
		"unchanged": false, "status": "in-progress", "health": "on-track", "archived": false,
	} {
		if got, ok := result[key]; !ok || got != want {
			t.Fatalf("result[%q] = %v, want %v", key, got, want)
		}
	}
	if _, present := result["team"]; present {
		t.Fatal("an absent team was rendered")
	}
}
