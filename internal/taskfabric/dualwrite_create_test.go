package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// dualWriteCreateFixture is a coordinator that prepares a fresh task/create the
// way Serve does under dual-write: the real create handler produces the legacy
// V2 document, and the V3 plan must project back to exactly that document.
type dualWriteCreateFixture struct {
	handler    *Handler
	repository string
	caller     gonostr.PubKey
	recipient  string
	now        time.Time
}

func newDualWriteCreateFixture(t *testing.T) *dualWriteCreateFixture {
	t.Helper()
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	owner := secret.Public().Hex()
	repository := nip34.RepoAddress(owner, "repo")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := PolicyReference{
		Coordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, owner, policyD),
		EventID:    strings.Repeat("c", 64),
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	ledger := &RelayLedger{
		Signer: signer, CanonicalAuthor: owner, MaterializerState: state,
		MaterializerConfig:      materializer.Config{ProtocolVersion: "3", MaterializerVersion: "qcb-test"},
		PolicyReferences:        map[string]PolicyReference{repository: policy},
		MigrationAuthorization:  allowA1Mutation(),
		StrictShadowEquivalence: true,
		// A fresh create: no canonical state exists yet.
		taskStateEvents: func(context.Context, string) ([]*gonostr.Event, error) { return nil, nil },
	}
	caller := gonostr.Generate().Public()
	handler := &Handler{
		Ledger: ledger, Recipient: owner, Audit: discardAudit{},
		ACL:       map[string]CallerPolicy{caller.Hex(): {Roles: []Role{RoleAdmin, RoleDispatcher}, Repositories: []string{"*"}}},
		DualWrite: &DualWriteConfig{Enabled: true, StrictShadowEquivalence: true, PolicyReferences: map[string]PolicyReference{repository: policy}},
	}
	return &dualWriteCreateFixture{
		handler: handler, repository: repository, caller: caller, recipient: owner,
		// Deliberately sub-second: a coordinator's clock is not aligned to the
		// second, and a prepared mutation must still be representable.
		now: time.Unix(1_700_000_000, 901_414_000).UTC(),
	}
}

func (f *dualWriteCreateFixture) prepareCreate(t *testing.T, params map[string]any) *PreparedIntent {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("task/create", f.recipient, params, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	prepared, err := f.handler.PrepareIntent(context.Background(), command, f.now)
	if err != nil {
		t.Fatalf("task/create was refused under dual-write with strict shadow equivalence: %v", err)
	}
	return prepared
}

// The V2 compatibility document is read back from V3 alone, so every V2 field
// the create handler stamps must survive the round trip. Creator and last-change
// time did not: V3 declared them and no operation ever carried them, so a plain
// create was refused for a mismatch it could never resolve.
func TestTaskCreateUnderDualWriteProjectsCreatorAndUpdateTime(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	prepared := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created", "priority": "P2",
	})
	bundle := prepared.Bundle
	if bundle == nil || bundle.ResultIssue == nil || bundle.CompatibilityEvent == nil {
		t.Fatalf("create prepared no compatibility projection: %#v", bundle)
	}
	if bundle.ResultIssue.CreatedBy != fixture.caller.Hex() {
		t.Fatalf("projected created_by = %q, want the caller %q", bundle.ResultIssue.CreatedBy, fixture.caller.Hex())
	}
	second := fixture.now.Truncate(time.Second)
	if got := bundle.ResultIssue.Created.AsTime().UTC(); !got.Equal(second) {
		t.Fatalf("projected created_at = %s, want the protocol-representable %s", got, second)
	}
	if got := bundle.ResultIssue.Updated.AsTime().UTC(); !got.Equal(second) {
		t.Fatalf("projected updated_at = %s, want the protocol-representable %s", got, second)
	}
	// The same values must be in V3 itself, because that is what the local
	// index materializes; a projection that only the coordinator can compute
	// would leave every bd reader without a creator.
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Task.CreatedBy != fixture.caller.Hex() || checkpoint.Task.UpdatedAt == nil || *checkpoint.Task.UpdatedAt != second.Unix() {
		t.Fatalf("V3 state lost creator or update time: created_by=%q updated_at=%v", checkpoint.Task.CreatedBy, checkpoint.Task.UpdatedAt)
	}
}

// The published V2 event, the projection, and the legacy document are one
// document. Parsing what a V2-only client would read must reproduce it.
func TestTaskCreateUnderDualWritePublishesTheProjectionItProved(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	prepared := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-2", "title": "published",
		"description": "body", "assignee": "agent-a", "labels": []string{"bug"},
	})
	parsed, err := nip34.ParseTaskStateEvent(prepared.Bundle.CompatibilityEvent)
	if err != nil {
		t.Fatal(err)
	}
	parsedDocument, err := taskmodel.FromProto(parsed)
	if err != nil {
		t.Fatal(err)
	}
	projectedDocument, err := taskmodel.FromProto(prepared.Bundle.ResultIssue)
	if err != nil {
		t.Fatal(err)
	}
	if !taskmodel.MaterialEqual(parsedDocument, projectedDocument) {
		left, _ := json.Marshal(parsedDocument)
		right, _ := json.Marshal(projectedDocument)
		t.Fatalf("published V2 event differs from the projection it was built from:\n%s\n%s", left, right)
	}
	if parsedDocument.CreatedBy != fixture.caller.Hex() || parsedDocument.Updated == "" {
		t.Fatalf("V2-only clients would read no creator or update time: %#v", parsedDocument)
	}
}

// A mismatch must say which fields disagree. Diagnosing this bug otherwise
// required rebuilding the coordinator with print statements and rerunning it
// against live relays.
func TestShadowMismatchNamesTheDisagreeingFields(t *testing.T) {
	bundle, _, _ := testPlannedMutationBundle(t)
	drifted := cloneIssue(bundle.ResultIssue)
	drifted.Title += " drift"
	drifted.Assignee = "someone-else"
	err := assertV2ShadowEquivalent(drifted, bundle)
	if err == nil {
		t.Fatal("drifted legacy document was accepted")
	}
	for _, field := range []string{"title", "assignee"} {
		if !strings.Contains(err.Error(), field) {
			t.Fatalf("mismatch did not name %q: %v", field, err)
		}
	}
	if strings.Contains(err.Error(), "drift") {
		t.Fatalf("mismatch reported task content rather than field names: %v", err)
	}
}

// commit stores what the executor would store, so the next prepared mutation
// sees the exact prior projection and replay basis.
func (f *dualWriteCreateFixture) commit(t *testing.T, prepared *PreparedIntent) {
	t.Helper()
	ledger := f.handler.Ledger.(*RelayLedger)
	bundle := prepared.Bundle
	stored, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis, allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "")
	if err != nil {
		t.Fatal(err)
	}
	previous := ""
	if current, err := ledger.MaterializerState.Load(context.Background(), bundle.Repository, bundle.TaskID); err == nil && current != nil {
		previous = current.CheckpointID
	}
	if err := ledger.MaterializerState.Store(context.Background(), previous, stored); err != nil {
		t.Fatal(err)
	}
	// The next read is the coordinator's real read: the V2 event this bundle
	// publishes, assembled by the same interchange reader production uses. A
	// test that substituted the projection instead would never see what that
	// reader adds to it.
	published := cloneBundleEventPointer(bundle.CompatibilityEvent)
	ledger.taskStateEvents = func(context.Context, string) ([]*gonostr.Event, error) {
		return []*gonostr.Event{published}, nil
	}
}

func (f *dualWriteCreateFixture) prepare(t *testing.T, method string, params map[string]any) *PreparedIntent {
	t.Helper()
	command, err := nip34.BuildContextVMCommand(method, f.recipient, params, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	prepared, err := f.handler.PrepareIntent(context.Background(), command, f.now)
	if err != nil {
		t.Fatalf("%s was refused under dual-write with strict shadow equivalence: %v", method, err)
	}
	return prepared
}

// The create is only the first mutation of a workflow. Every later mutation
// stamps the same V2 fields from the same clock, so each is a fresh chance for
// the two projections to disagree.
func TestTaskLifecycleUnderDualWriteKeepsProjectionsEquivalent(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created", "priority": "P2",
	})
	fixture.commit(t, created)

	// Each later mutation advances the coordinator's clock by a fraction of a
	// second, which is exactly the resolution the protocol cannot carry.
	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	updated := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "renamed",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
	})
	if updated.Bundle.ResultIssue.Title != "renamed" {
		t.Fatalf("update did not project the new title: %#v", updated.Bundle.ResultIssue)
	}
	if updated.Bundle.ResultIssue.CreatedBy != fixture.caller.Hex() {
		t.Fatalf("update dropped the creator: %#v", updated.Bundle.ResultIssue)
	}
	if !updated.Bundle.ResultIssue.Updated.AsTime().After(created.Bundle.ResultIssue.Updated.AsTime()) {
		t.Fatalf("update did not advance updated_at: %s", updated.Bundle.ResultIssue.Updated.AsTime())
	}
	fixture.commit(t, updated)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	closed := fixture.prepare(t, "task/close", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1",
		"base_event_id": updated.Bundle.CompatibilityEvent.ID.Hex(),
	})
	if closed.Bundle.ResultIssue.Status.String() != "STATUS_CLOSED" {
		t.Fatalf("close did not project a closed task: %#v", closed.Bundle.ResultIssue)
	}
	if closed.Bundle.ResultIssue.CreatedBy != fixture.caller.Hex() ||
		!closed.Bundle.ResultIssue.Created.AsTime().Equal(created.Bundle.ResultIssue.Created.AsTime()) {
		t.Fatalf("close rewrote creation provenance: %#v", closed.Bundle.ResultIssue)
	}
}

// A client whose only view of a task is the V3 projection cites the
// compatibility revision the checkpoint published. The coordinator recomputes
// that revision from its own authoritative V2 state, so the compare-and-set is
// exact in either vocabulary -- and refusing the second would refuse every
// mutation an index-backed client can make.
func TestTaskBaseAcceptsEitherRevisionVocabularyAndRefusesAnythingElse(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created",
	})
	record := &TaskRecord{Issue: cloneIssue(created.Bundle.ResultIssue), EventID: created.Bundle.CompatibilityEvent.ID.Hex()}

	if err := checkTaskBase(record, record.EventID); err != nil {
		t.Fatalf("the canonical V2 event ID was refused: %v", err)
	}
	compatibility := taskCompatibilityRevision(record.Issue)
	if compatibility == "" || compatibility == record.EventID {
		t.Fatalf("compatibility revision %q is empty or an event ID", compatibility)
	}
	if compatibility != created.Bundle.CompatibilityRevision {
		t.Fatalf("recomputed revision %s differs from the checkpoint's %s", compatibility, created.Bundle.CompatibilityRevision)
	}
	if err := checkTaskBase(record, compatibility); err != nil {
		t.Fatalf("the published compatibility revision was refused: %v", err)
	}
	for _, stale := range []string{"", strings.Repeat("f", 64)} {
		if err := checkTaskBase(record, stale); err == nil {
			t.Fatalf("base %q was accepted", stale)
		}
	}
}

// An imported document carries the exporting repository's edge provenance and a
// count derived from a different projection. Both are restated from what the
// operation this coordinator signs will actually record.
func TestImportedDependencyProvenanceAndCountAreRestated(t *testing.T) {
	at := time.Unix(1_700_000_500, 0).UTC()
	issue := &beadspb.Issue{
		Id: "task-1", Title: "imported",
		Dependencies: []*beadspb.Dependency{{
			IssueId: "task-1", DependsOnId: "task-2", Type: "blocks",
			CreatedAt: timestamppb.New(time.Unix(1, 0).UTC()), CreatedBy: "an-exporting-repository",
		}},
	}
	alignDependencyCompatibilityProvenance(issue, nil, "coordinator", at)
	alignDependencyCompatibilityCount(issue)
	edge := issue.Dependencies[0]
	if edge.CreatedBy != "coordinator" || !edge.CreatedAt.AsTime().Equal(at) {
		t.Fatalf("imported edge kept foreign provenance: %#v", edge)
	}
	if issue.DependencyCount == nil || *issue.DependencyCount != 1 {
		t.Fatalf("dependency count = %v, want 1", issue.DependencyCount)
	}

	// An edge V3 already holds keeps the provenance V3 holds for it, so an
	// unrelated mutation cannot appear to re-author it.
	existingAt := int64(1_600_000_000)
	alignDependencyCompatibilityProvenance(issue, []protocol.TaskDependency{{
		Target: "task-2", Type: "blocks", CreatedAt: &existingAt, CreatedBy: "original-author",
	}}, "coordinator", at)
	edge = issue.Dependencies[0]
	if edge.CreatedBy != "original-author" || edge.CreatedAt.AsTime().Unix() != existingAt {
		t.Fatalf("an existing edge was re-authored: %#v", edge)
	}
}
