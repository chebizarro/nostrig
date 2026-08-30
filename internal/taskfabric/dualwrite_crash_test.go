package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

type crashSignal struct{ boundary string }

type crashPreparingLedger struct {
	mu            sync.Mutex
	signer        nip34.Signer
	config        materializer.Config
	authorization materializer.AuthorizationDecision
	bundles       []*MutationBundle
}

func (l *crashPreparingLedger) GetTask(context.Context, string) (*beadspb.Issue, error) {
	return nil, nil
}
func (l *crashPreparingLedger) GetQueue(context.Context, string, string) (*QueueRecord, error) {
	return nil, nil
}
func (l *crashPreparingLedger) MutateTask(context.Context, string, TaskMutation) (*TaskRecord, error) {
	return nil, fmt.Errorf("legacy task mutation path used")
}
func (l *crashPreparingLedger) MutateQueue(context.Context, string, string, QueueMutation) (*QueueRecord, error) {
	return nil, fmt.Errorf("legacy queue mutation path used")
}
func (l *crashPreparingLedger) PrepareQueueMutation(context.Context, QueueMutationRequest, QueueMutation) (*MutationBundle, error) {
	return nil, fmt.Errorf("unexpected queue mutation")
}
func (l *crashPreparingLedger) PrepareTaskMutation(ctx context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	decision, err := mutate(nil)
	if err != nil {
		return nil, err
	}
	desired := cloneIssue(decision.Issue)
	// The frozen Phase 0 materializer does not derive audit-only CreatedBy or
	// Updated fields. Use the V3-representable legacy surface for this recovery
	// fixture; the acceptance assertion below compares every emitted V2 field.
	desired.CreatedBy = ""
	desired.Updated = nil
	bundle, err := PlanTaskMutation(ctx, TaskMutationPlanRequest{
		Intent: TaskMutationIntent{
			CommandID: request.CommandID, Repository: request.Repository, Desired: desired,
			Policy: request.Policy, At: request.At, Delete: decision.Delete, DeleteReason: request.DeleteReason,
		},
		Config: l.config, Signer: l.signer, Authorization: l.authorization,
	})
	if err != nil {
		return nil, err
	}
	if err := assertV2ShadowEquivalent(desired, bundle); err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.bundles = append(l.bundles, cloneMutationBundle(bundle))
	l.mu.Unlock()
	return bundle, nil
}

func (l *crashPreparingLedger) preparedBundles() []*MutationBundle {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]*MutationBundle, 0, len(l.bundles))
	for _, bundle := range l.bundles {
		out = append(out, cloneMutationBundle(bundle))
	}
	return out
}

type crashStateRepository struct {
	inner       MaterializerStateRepository
	beforeStore bool
	afterStore  bool
	stores      int
}

func (r *crashStateRepository) Load(ctx context.Context, repository, taskID string) (*StoredMaterializerState, error) {
	return r.inner.Load(ctx, repository, taskID)
}
func (r *crashStateRepository) Store(ctx context.Context, previous string, next StoredMaterializerState) error {
	if r.beforeStore {
		r.beforeStore = false
		panic(crashSignal{boundary: "before_state_store"})
	}
	if err := r.inner.Store(ctx, previous, next); err != nil {
		return err
	}
	r.stores++
	if r.afterStore {
		r.afterStore = false
		panic(crashSignal{boundary: "after_state_store"})
	}
	return nil
}

type crashOrderedPublisher struct {
	*fakeOrderedPublisher
	panicAfterEnqueue bool
}

func (p *crashOrderedPublisher) EnqueueSignedBundle(ctx context.Context, bundle nip34.SignedPublicationBundle) (*nip34.BundleReport, error) {
	report, err := p.fakeOrderedPublisher.EnqueueSignedBundle(ctx, bundle)
	if err == nil && p.panicAfterEnqueue {
		p.panicAfterEnqueue = false
		panic(crashSignal{boundary: "after_outbox_enqueue"})
	}
	return report, err
}

type crashPublicationRecorder struct {
	events     []*gonostr.Event
	panicAfter bool
}

func (r *crashPublicationRecorder) publish(_ context.Context, event *gonostr.Event) error {
	r.events = append(r.events, cloneBundleEventPointer(event))
	if r.panicAfter {
		r.panicAfter = false
		panic(crashSignal{boundary: "after_response_publish"})
	}
	return nil
}

type crashHarness struct {
	t              *testing.T
	now            time.Time
	journalPath    string
	statePath      string
	command        *gonostr.Event
	ledger         *crashPreparingLedger
	publisher      *crashOrderedPublisher
	state          *crashStateRepository
	responses      *crashPublicationRecorder
	responseSigner nip34.Signer
	policy         PolicyReference
}

func newCrashHarness(t *testing.T) *crashHarness {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	responseSigner, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a4-crash-test"}
	authorization := allowA1Mutation()
	policy := compilerIntent(compilerTestIssue()).Policy
	repository := compilerTestIssue().Repository
	params, _ := json.Marshal(map[string]any{
		"repo_addr": repository, "task_id": "task-1", "title": "Crash-safe task", "description": "same fields for old and new clients", "priority": "P2",
	})
	request := cascontextvm.Request{ID: json.RawMessage(`"a4-request"`), Method: "task/create", Params: params}
	content, _ := json.Marshal(request)
	command := &gonostr.Event{ID: testID(230), PubKey: testPubKey(1), Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(now.Unix()), Content: string(content)}
	statePath := filepath.Join(t.TempDir(), "materializer.json")
	stateDisk, err := OpenJSONMaterializerStateRepository(statePath)
	if err != nil {
		t.Fatal(err)
	}
	return &crashHarness{
		t: t, now: now, journalPath: filepath.Join(t.TempDir(), "journal.json"), statePath: statePath, command: command,
		ledger:    &crashPreparingLedger{signer: responseSigner, config: config, authorization: authorization},
		publisher: &crashOrderedPublisher{fakeOrderedPublisher: newFakeOrderedPublisher()},
		state:     &crashStateRepository{inner: stateDisk}, responses: &crashPublicationRecorder{}, responseSigner: responseSigner, policy: policy,
	}
}

func (h *crashHarness) openJournal() *CommandJournal {
	h.t.Helper()
	journal, err := OpenCommandJournal(h.journalPath, time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	return journal
}

func (h *crashHarness) processor(journal *CommandJournal, crashPhase CommandPhase) *commandProcessor {
	h.t.Helper()
	repository := compilerTestIssue().Repository
	handler := testHandler(h.ledger)
	handler.DualWrite = &DualWriteConfig{PolicyReferences: map[string]PolicyReference{repository: h.policy}}
	executor := &MutationExecutor{
		Journal: journal, Publisher: h.publisher, State: h.state, Handler: handler,
		Config: h.ledger.config, Authorization: h.ledger.authorization, Now: func() time.Time { return h.now },
	}
	processor := &commandProcessor{
		journal: journal, handler: handler, executor: executor, signer: h.responseSigner, now: func() time.Time { return h.now },
		publishPlain: h.responses.publish, reportError: func(string, error, *gonostr.Event) {},
	}
	if crashPhase != "" {
		crashed := false
		processor.phaseHook = func(phase CommandPhase) {
			if !crashed && phase == crashPhase {
				crashed = true
				panic(crashSignal{boundary: string(phase)})
			}
		}
	}
	executor.PhaseHook = processor.hook
	return processor
}

func catchCrash(fn func() error) (err error, crashed bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(crashSignal); !ok {
				panic(recovered)
			}
			crashed = true
		}
	}()
	err = fn()
	return err, false
}

func (h *crashHarness) restartAndFinish() *CommandRecord {
	h.t.Helper()
	stateDisk, err := OpenJSONMaterializerStateRepository(h.statePath)
	if err != nil {
		h.t.Fatal(err)
	}
	h.state.inner = stateDisk
	journal := h.openJournal()
	pending, err := journal.Pending()
	if err != nil {
		h.t.Fatal(err)
	}
	if len(pending) != 1 {
		h.t.Fatalf("restart pending=%d want=1", len(pending))
	}
	if err := h.processor(journal, "").Resume(context.Background(), pending[0]); err != nil {
		h.t.Fatal(err)
	}
	pending, err = journal.Pending()
	if err != nil || len(pending) != 0 {
		h.t.Fatalf("recovery left pending commands=%#v err=%v", pending, err)
	}
	record, created, err := journal.Begin(h.command, h.command, false, h.now)
	if err != nil || created {
		h.t.Fatalf("reload completed command created=%v err=%v", created, err)
	}
	if record.Phase != CommandComplete || !record.BundleReleased {
		h.t.Fatalf("completed record phase=%s released=%v", record.Phase, record.BundleReleased)
	}
	return record
}

func TestDualWriteCrashRecoveryAtEveryJournalPhase(t *testing.T) {
	phases := []CommandPhase{
		CommandReceived, CommandBundlePrepared, CommandOperationsQuorum, CommandMaterialized,
		CommandCheckpointQuorum, CommandCompatibilityQuorum, CommandAuxiliaryQuorum,
		CommandResponsePending, CommandComplete,
	}
	for _, phase := range phases {
		t.Run(string(phase), func(t *testing.T) {
			h := newCrashHarness(t)
			journal := h.openJournal()
			err, crashed := catchCrash(func() error {
				return h.processor(journal, phase).processCommand(context.Background(), h.command, h.command, false)
			})
			if err != nil || !crashed {
				t.Fatalf("boundary %s err=%v crashed=%v", phase, err, crashed)
			}
			record := h.restartAndFinish()
			h.assertRecovered(record)
		})
	}
}

func TestDualWriteCrashRecoveryAtNonPhaseDurableBoundaries(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*crashHarness)
	}{
		{name: "outbox_enqueue", setup: func(h *crashHarness) { h.publisher.panicAfterEnqueue = true }},
		{name: "materializer_before_store", setup: func(h *crashHarness) { h.state.beforeStore = true }},
		{name: "materializer_after_store", setup: func(h *crashHarness) { h.state.afterStore = true }},
		{name: "response_publication", setup: func(h *crashHarness) { h.responses.panicAfter = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newCrashHarness(t)
			tc.setup(h)
			journal := h.openJournal()
			err, crashed := catchCrash(func() error {
				return h.processor(journal, "").processCommand(context.Background(), h.command, h.command, false)
			})
			if err != nil || !crashed {
				t.Fatalf("boundary %s err=%v crashed=%v", tc.name, err, crashed)
			}
			record := h.restartAndFinish()
			h.assertRecovered(record)
		})
	}
}

func TestDualWriteSignedPreparationBeforeJournalSaveIsDeterministic(t *testing.T) {
	h := newCrashHarness(t)
	handler := testHandler(h.ledger)
	handler.DualWrite = &DualWriteConfig{PolicyReferences: map[string]PolicyReference{compilerTestIssue().Repository: h.policy}}
	first, err := handler.PrepareIntent(context.Background(), h.command, h.now)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate termination after signing but before SaveBundle, then prepare again.
	second, err := handler.PrepareIntent(context.Background(), h.command, h.now)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first.Bundle)
	secondJSON, _ := json.Marshal(second.Bundle)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("re-preparation changed signed bundle IDs\n%s\n%s", firstJSON, secondJSON)
	}
}

func (h *crashHarness) assertRecovered(record *CommandRecord) {
	h.t.Helper()
	if record.MutationBundle == nil || record.Response == nil {
		h.t.Fatalf("completed record omitted bundle/response: %#v", record)
	}
	bundle := record.MutationBundle
	if h.publisher.releases != 1 {
		h.t.Fatalf("bundle releases=%d want=1", h.publisher.releases)
	}
	wantStages := make([]nip34.PublicationStage, 0, len(bundle.Operations)+2+len(bundle.AuxiliaryEvents))
	for range bundle.Operations {
		wantStages = append(wantStages, nip34.PublicationStageOperation)
	}
	wantStages = append(wantStages, nip34.PublicationStageCheckpoint, nip34.PublicationStageCompatibility)
	for range bundle.AuxiliaryEvents {
		wantStages = append(wantStages, nip34.PublicationStageAuxiliary)
	}
	if !reflect.DeepEqual(h.publisher.published, wantStages) {
		h.t.Fatalf("publication sequence=%v want=%v", h.publisher.published, wantStages)
	}
	if h.state.stores != 1 {
		h.t.Fatalf("materializer successful stores=%d want=1", h.state.stores)
	}
	stored, err := h.state.Load(context.Background(), bundle.Repository, bundle.TaskID)
	if err != nil {
		h.t.Fatal(err)
	}
	if stored.CheckpointID != bundle.CheckpointEvent.ID.Hex() || string(stored.CheckpointJSON) != bundle.CheckpointEvent.Content {
		h.t.Fatalf("final exact checkpoint differs: %#v", stored)
	}
	basisJSON, _ := json.Marshal(bundle.ResultReplayBasis)
	if string(stored.ReplayBasisJSON) != string(basisJSON) {
		h.t.Fatalf("final exact replay basis differs\n%s\n%s", stored.ReplayBasisJSON, basisJSON)
	}
	prepared := h.ledger.preparedBundles()
	if len(prepared) != 1 {
		h.t.Fatalf("mutation prepared %d times; signed IDs changed on recovery", len(prepared))
	}
	for i := range prepared[0].Operations {
		if prepared[0].Operations[i].Event.ID != bundle.Operations[i].Event.ID {
			h.t.Fatalf("operation %d was re-signed", i)
		}
	}
	if len(h.responses.events) == 0 {
		h.t.Fatal("ACK was never published")
	}
	firstID, firstContent := h.responses.events[0].ID, h.responses.events[0].Content
	for _, response := range h.responses.events[1:] {
		if response.ID != firstID || response.Content != firstContent {
			h.t.Fatalf("response recovery created a new signed ACK: %s/%s", firstID.Hex(), response.ID.Hex())
		}
	}
}

func TestDualWriteEndToEndACKPreservesProjectedV2Fields(t *testing.T) {
	h := newCrashHarness(t)
	journal := h.openJournal()
	if err := h.processor(journal, "").processCommand(context.Background(), h.command, h.command, false); err != nil {
		t.Fatal(err)
	}
	record, created, err := journal.Begin(h.command, h.command, false, h.now)
	if err != nil || created {
		t.Fatalf("load completed command created=%v err=%v", created, err)
	}
	body := decodeAtomicResponse(t, record.Response)
	if body.Error != nil {
		t.Fatalf("ACK error: %#v", body.Error)
	}
	bundle := record.MutationBundle
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(bundle.CheckpointEvent)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := materializer.ProjectV3ToV2(checkpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	compatibility, err := nip34.ParseTaskStateEvent(bundle.CompatibilityEvent)
	if err != nil {
		t.Fatal(err)
	}
	projectedDoc, _ := taskmodel.FromProto(projected)
	compatibilityDoc, _ := taskmodel.FromProto(compatibility)
	projectedJSON, _ := taskmodel.EncodeCanonical(projectedDoc)
	compatibilityJSON, _ := taskmodel.EncodeCanonical(compatibilityDoc)
	ackTaskJSON, _ := json.Marshal(body.Result["task"])
	var ackTask taskmodel.IssueDocument
	if err := json.Unmarshal(ackTaskJSON, &ackTask); err != nil {
		t.Fatalf("decode legacy ACK task: %v\n%s", err, ackTaskJSON)
	}
	ackCanonical, _ := taskmodel.EncodeCanonical(&ackTask)
	if string(projectedJSON) != string(compatibilityJSON) || string(projectedJSON) != string(ackCanonical) {
		t.Fatalf("old/new V2 fields diverged after ACK\nprojected=%s\ncompatibility=%s\nack=%s", projectedJSON, compatibilityJSON, ackCanonical)
	}
	if body.Result["event_id"] != bundle.CompatibilityEvent.ID.Hex() || body.Result["revision"] != bundle.CompatibilityEvent.ID.Hex() {
		t.Fatalf("legacy revision fields diverged: %#v", body.Result)
	}
}
