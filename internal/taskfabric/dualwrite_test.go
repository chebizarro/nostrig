package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func testPlannedMutationBundle(t *testing.T) (*MutationBundle, materializer.Config, materializer.AuthorizationDecision) {
	t.Helper()
	signer, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a3-test"}
	authorization := allowA1Mutation()
	bundle, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()), Config: config, Signer: signer, Authorization: authorization,
	})
	if err != nil {
		t.Fatal(err)
	}
	bundle.LegacyResult = json.RawMessage(`{"task_id":"task-1","status":"open","event_id":"` + bundle.CompatibilityEvent.ID.Hex() + `","revision":"` + bundle.CompatibilityEvent.ID.Hex() + `"}`)
	return bundle, config, authorization
}

func TestV2ShadowEquivalenceRejectsAnyLegacyProjectionDrift(t *testing.T) {
	bundle, _, _ := testPlannedMutationBundle(t)
	if err := assertV2ShadowEquivalent(bundle.ResultIssue, bundle); err != nil {
		t.Fatalf("identical legacy and V3 projection differ: %v", err)
	}
	drifted := cloneIssue(bundle.ResultIssue)
	drifted.Title += " drift"
	if err := assertV2ShadowEquivalent(drifted, bundle); err == nil {
		t.Fatal("V2 shadow mismatch was accepted")
	}
}

func TestMutationMethodRegistryClassifiesEveryExistingMutation(t *testing.T) {
	want := map[string]MutationKind{
		"task/create": MutationTask, "task/claim": MutationTask, "task/release": MutationTask, "task/assign": MutationTask,
		"task/update": MutationTask, "task/close": MutationTask, "task/defer": MutationTask, "task/undefer": MutationTask,
		"task/reopen": MutationTask, "task/archive": MutationTask, "task/unarchive": MutationTask,
		"task/pin": MutationTask, "task/unpin": MutationTask, "task/hook": MutationTask, "task/unhook": MutationTask,
		"task/duplicate": MutationTask, "task/duplicate-merge": MutationTask,
		"task/delete": MutationTask, "task/restore": MutationTask, "task/purge": MutationTask,
		"queue/enqueue": MutationQueue, "queue/claim-next": MutationTask, "queue/dequeue": MutationTask,
		"task/comment-add": MutationComment, "task/comment-edit": MutationComment, "task/comment-delete": MutationComment, "task/note-add": MutationComment,
	}
	for method, mutation := range want {
		descriptor, ok := methodDescriptor(method)
		if !ok || descriptor.Mutation != mutation {
			t.Fatalf("method %s mutation=%q ok=%v want=%q", method, descriptor.Mutation, ok, mutation)
		}
	}
	for _, method := range []string{"task/quality-status", "queue/list"} {
		descriptor, ok := methodDescriptor(method)
		if !ok || descriptor.Mutation != MutationNone {
			t.Fatalf("read method %s routed as mutation %q", method, descriptor.Mutation)
		}
	}
}

func TestCommandJournalDependencyBarrierAndIndexObservation(t *testing.T) {
	bundle, _, _ := testPlannedMutationBundle(t)
	bundle.DependencyValidation = &dependency.ValidatedDelta{
		Repository: bundle.Repository, SourceTaskID: bundle.TaskID,
		Delta: dependency.EdgeDelta{Removes: []string{"edge-old"}}, SnapshotToken: "snapshot", PolicyRevision: "policy",
	}
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	command := testMutationCommand(t, now)
	record, _, err := journal.Begin(command, command, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.SaveBundle(record.EventID, bundle, now); err != nil {
		t.Fatal(err)
	}
	barrier, err := journal.LatestDependencyBundle(bundle.Repository, "different-command")
	if err != nil {
		t.Fatal(err)
	}
	if barrier == nil || barrier.Phase != CommandBundlePrepared || barrier.Bundle.DependencyValidation == nil {
		t.Fatalf("dependency barrier was not recovered: %#v", barrier)
	}
	snapshot := dependency.GraphSnapshot{Tasks: []dependency.GraphTask{{
		TaskID: bundle.TaskID, FrontierDigest: bundle.ResultCheckpoint.FrontierDigest, Completeness: indexstore.CompletenessComplete,
	}}}
	if !dependencyBundleIndexed(snapshot, barrier.Bundle) {
		t.Fatal("matching active task frontier did not satisfy barrier")
	}
	snapshot.Tasks[0].FrontierDigest = "stale"
	if dependencyBundleIndexed(snapshot, barrier.Bundle) {
		t.Fatal("stale active task frontier satisfied barrier")
	}
}

func TestDependencyConflictMapping(t *testing.T) {
	err := dependencyConflict(&dependency.CycleError{EdgeID: "edge", Relation: dependency.RelationBlocks, Path: []string{"a", "b", "a"}})
	conflict, ok := err.(*ConflictError)
	if !ok || conflict.Reason != "dependency_cycle" || conflict.EdgeID != "edge" || !reflect.DeepEqual(conflict.Path, []string{"a", "b", "a"}) {
		t.Fatalf("cycle conflict mapping=%#v", err)
	}
}

func TestMutationExecutorPublishesInOrderMaterializesAndBuildsProofACK(t *testing.T) {
	bundle, config, authorization := testPlannedMutationBundle(t)
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "journal.json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	command := testMutationCommand(t, now)
	record, _, err := journal.Begin(command, command, false, now)
	if err != nil {
		t.Fatal(err)
	}
	record, err = journal.SaveBundle(record.EventID, bundle, now)
	if err != nil {
		t.Fatal(err)
	}
	publisher := newFakeOrderedPublisher()
	var phases []CommandPhase
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: state, Handler: &Handler{}, Config: config,
		Authorization: authorization, Now: func() time.Time { return now },
		PhaseHook: func(phase CommandPhase) { phases = append(phases, phase) },
	}
	advanced, response, err := executor.Run(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}
	if advanced.Phase != CommandAuxiliaryQuorum || response == nil {
		t.Fatalf("phase=%s response=%#v", advanced.Phase, response)
	}
	wantStages := make([]nip34.PublicationStage, 0, len(bundle.Operations)+2)
	for range bundle.Operations {
		wantStages = append(wantStages, nip34.PublicationStageOperation)
	}
	wantStages = append(wantStages, nip34.PublicationStageCheckpoint, nip34.PublicationStageCompatibility)
	if !reflect.DeepEqual(publisher.published, wantStages) {
		t.Fatalf("publication order=%v want=%v", publisher.published, wantStages)
	}
	stored, err := state.Load(context.Background(), bundle.Repository, bundle.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CheckpointID != bundle.CheckpointEvent.ID.Hex() || stored.CompatibilityEventID != bundle.CompatibilityEvent.ID.Hex() {
		t.Fatalf("stored state=%#v", stored)
	}
	body := decodeAtomicResponse(t, response)
	if body.Error != nil {
		t.Fatalf("ACK error: %#v", body.Error)
	}
	if body.Result["event_id"] != bundle.CompatibilityEvent.ID.Hex() || body.Result["revision"] != bundle.CompatibilityEvent.ID.Hex() {
		t.Fatalf("legacy fields changed: %#v", body.Result)
	}
	if body.Result["operation_id"] != bundle.Operations[0].Event.ID.Hex() || body.Result["v3_revision"] != bundle.CheckpointEvent.ID.Hex() || body.Result["compatibility_revision"] != bundle.CompatibilityRevision {
		t.Fatalf("proof metadata missing: %#v", body.Result)
	}
	taskV3, ok := body.Result["task_v3"].(map[string]any)
	if !ok || taskV3["id"] != bundle.ResultCheckpoint.Task.ID || taskV3["status"] != bundle.ResultCheckpoint.Task.Status {
		t.Fatalf("task_v3 ACK missing persisted state: %#v", body.Result["task_v3"])
	}
	frontier, ok := body.Result["frontier"].([]any)
	if !ok || len(frontier) != len(bundle.ExpectedFrontier) {
		t.Fatalf("frontier=%#v want=%v", body.Result["frontier"], bundle.ExpectedFrontier)
	}
	wantPhases := []CommandPhase{CommandOperationsQuorum, CommandMaterialized, CommandCheckpointQuorum, CommandCompatibilityQuorum, CommandAuxiliaryQuorum}
	if !reflect.DeepEqual(phases, wantPhases) {
		t.Fatalf("phase hooks=%v want=%v", phases, wantPhases)
	}

	published := len(publisher.published)
	replayed, replayResponse, err := executor.Run(context.Background(), advanced)
	if err != nil || replayed.Phase != CommandAuxiliaryQuorum {
		t.Fatalf("replay phase=%v err=%v", replayed.Phase, err)
	}
	if len(publisher.published) != published || replayResponse.Content != response.Content {
		t.Fatalf("replay republished or changed response: publishes=%d/%d response=%q/%q", len(publisher.published), published, replayResponse.Content, response.Content)
	}
}

func testMutationCommand(t *testing.T, at time.Time) *gonostr.Event {
	t.Helper()
	request := cascontextvm.Request{ID: json.RawMessage(`"request-1"`), Method: "task/create", Params: json.RawMessage(`{"task_id":"task-1"}`)}
	content, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return &gonostr.Event{ID: testID(210), PubKey: testPubKey(1), Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(at.Unix()), Content: string(content)}
}

type fakeOrderedPublisher struct {
	bundle     nip34.SignedPublicationBundle
	enabled    nip34.PublicationStage
	quorum     map[nip34.PublicationStage]bool
	published  []nip34.PublicationStage
	blockStage nip34.PublicationStage
	releases   int
}

func newFakeOrderedPublisher() *fakeOrderedPublisher {
	return &fakeOrderedPublisher{quorum: make(map[nip34.PublicationStage]bool)}
}

func (p *fakeOrderedPublisher) EnqueueSignedBundle(_ context.Context, bundle nip34.SignedPublicationBundle) (*nip34.BundleReport, error) {
	if p.bundle.BundleID == "" {
		p.bundle = bundle
	}
	p.enabled = firstFakeStage(bundle)
	p.publishEnabled()
	return p.report(), nil
}

func (p *fakeOrderedPublisher) AdvanceBundle(_ context.Context, bundleID string) (*nip34.BundleReport, error) {
	if p.bundle.BundleID != bundleID {
		return nil, errors.New("bundle not found")
	}
	if !p.quorum[p.enabled] {
		p.publishEnabled()
		return p.report(), nil
	}
	p.enabled = nextFakeStage(p.bundle, p.enabled)
	p.publishEnabled()
	return p.report(), nil
}

func (p *fakeOrderedPublisher) BundleStatus(bundleID string) (*nip34.BundleReport, error) {
	if p.bundle.BundleID != bundleID {
		return nil, errors.New("bundle not found")
	}
	return p.report(), nil
}

func (p *fakeOrderedPublisher) ReleaseBundle(bundleID string) error {
	if p.bundle.BundleID != bundleID {
		return errors.New("bundle not found")
	}
	p.releases++
	return nil
}

func (p *fakeOrderedPublisher) publishEnabled() {
	if p.enabled == "" || p.blockStage == p.enabled || p.quorum[p.enabled] {
		return
	}
	for _, publication := range p.bundle.Events {
		if publication.Stage == p.enabled {
			p.published = append(p.published, publication.Stage)
		}
	}
	p.quorum[p.enabled] = true
}

func (p *fakeOrderedPublisher) report() *nip34.BundleReport {
	report := &nip34.BundleReport{BundleID: p.bundle.BundleID, EnabledStage: p.enabled}
	present := map[nip34.PublicationStage]bool{}
	for _, publication := range p.bundle.Events {
		present[publication.Stage] = true
		report.Slots = append(report.Slots, nip34.BundleSlotReceipt{Stage: publication.Stage, Ordinal: publication.Ordinal, EventID: publication.Event.ID.Hex(), QuorumReached: p.quorum[publication.Stage]})
	}
	report.OperationsQuorum = !present[nip34.PublicationStageOperation] || p.quorum[nip34.PublicationStageOperation]
	report.CheckpointQuorum = !present[nip34.PublicationStageCheckpoint] || p.quorum[nip34.PublicationStageCheckpoint]
	report.EntityQuorum = !present[nip34.PublicationStageEntity] || p.quorum[nip34.PublicationStageEntity]
	report.CompatibilityQuorum = !present[nip34.PublicationStageCompatibility] || p.quorum[nip34.PublicationStageCompatibility]
	report.AuxiliaryQuorum = !present[nip34.PublicationStageAuxiliary] || p.quorum[nip34.PublicationStageAuxiliary]
	report.RequiredStagesQuorum = report.OperationsQuorum && report.CheckpointQuorum && report.EntityQuorum && report.CompatibilityQuorum && report.AuxiliaryQuorum
	return report
}

func firstFakeStage(bundle nip34.SignedPublicationBundle) nip34.PublicationStage {
	for _, stage := range []nip34.PublicationStage{nip34.PublicationStageOperation, nip34.PublicationStageCheckpoint, nip34.PublicationStageEntity, nip34.PublicationStageCompatibility, nip34.PublicationStageAuxiliary} {
		for _, event := range bundle.Events {
			if event.Stage == stage {
				return stage
			}
		}
	}
	return ""
}

func nextFakeStage(bundle nip34.SignedPublicationBundle, current nip34.PublicationStage) nip34.PublicationStage {
	stages := []nip34.PublicationStage{nip34.PublicationStageOperation, nip34.PublicationStageCheckpoint, nip34.PublicationStageEntity, nip34.PublicationStageCompatibility, nip34.PublicationStageAuxiliary}
	seen := false
	for _, stage := range stages {
		if stage == current {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		for _, event := range bundle.Events {
			if event.Stage == stage {
				return stage
			}
		}
	}
	return current
}
