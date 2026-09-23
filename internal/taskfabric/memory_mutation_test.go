package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type testMemoryState struct {
	record   *indexstore.MemoryRecord
	casCount int
}

func (s *testMemoryState) LoadMemory(_ context.Context, _ indexstore.MemoryKey) (*indexstore.MemoryRecord, error) {
	if s.record == nil {
		return nil, nil
	}
	copy := *s.record
	copy.ReplayBasisJSON = append(json.RawMessage(nil), s.record.ReplayBasisJSON...)
	return &copy, nil
}

func (s *testMemoryState) CompareAndSwapMemory(_ context.Context, key indexstore.MemoryKey, expected string, snapshot protocol.MemorySnapshotV1, basis json.RawMessage) (*indexstore.MemoryRecord, error) {
	actual := ""
	if s.record != nil {
		actual = s.record.ProjectionDigest
	}
	if actual != expected {
		return nil, fmt.Errorf("unexpected memory CAS basis %q != %q", actual, expected)
	}
	record, err := memoryRecordForState(key, "generation-1", snapshot, basis)
	if err != nil {
		return nil, err
	}
	s.casCount++
	record.RowRevision = uint64(s.casCount)
	s.record = &record
	return s.LoadMemory(context.Background(), key)
}

type fixedMemoryPreparer struct {
	bundle  *MutationBundle
	request MemoryMutationRequest
}

func (p *fixedMemoryPreparer) PrepareMemoryMutation(_ context.Context, request MemoryMutationRequest) (*MutationBundle, error) {
	p.request = request
	return cloneMutationBundle(p.bundle), nil
}

type testMemoryPolicy struct{ decision MemoryPolicyDecision }

func (p testMemoryPolicy) ResolveMemoryPolicy(context.Context, MemoryPolicyRequest) (MemoryPolicyDecision, error) {
	return p.decision, nil
}

func TestPlanMemoryMutationPreservesSignedOperationAndSignsEntity(t *testing.T) {
	operation, policy := testSignedMemoryOperation(t, protocol.MemoryScopePersonal, protocol.MemoryActionRemember)
	snapshotSigner, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := PlanMemoryMutation(context.Background(), MemoryMutationPlanRequest{
		Mutation: MemoryMutationRequest{CommandID: strings.Repeat("a", 64), CommandSigner: operation.PubKey.Hex(), Repository: policy.repository,
			SignedOperation: *operation, Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}},
		SnapshotSigner: snapshotSigner, Config: MemoryRuntimeConfig{ProjectionGeneration: "generation-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindMemory || bundle.ResourceID == "" || bundle.TaskID != "" || bundle.CheckpointEvent != nil || bundle.CompatibilityEvent != nil {
		t.Fatalf("memory bundle shape=%#v", bundle)
	}
	if len(bundle.Operations) != 1 || bundle.Operations[0].Event.ID != operation.ID || bundle.EntityEvent == nil || bundle.ResultMemory == nil {
		t.Fatalf("memory bundle identities=%#v", bundle)
	}
	publications := signedPublicationBundle(bundle)
	gotStages := []nip34.PublicationStage{}
	for _, publication := range publications.Events {
		gotStages = append(gotStages, publication.Stage)
	}
	if !reflect.DeepEqual(gotStages, []nip34.PublicationStage{nip34.PublicationStageOperation, nip34.PublicationStageEntity}) {
		t.Fatalf("memory publication stages=%v", gotStages)
	}
	current, err := memoryRecordForState(indexstore.MemoryKey{Repository: policy.repository, MemoryID: bundle.ResourceID}, "generation-1", *bundle.ResultMemory, bundle.MemoryReplayBasis)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := PlanMemoryMutation(context.Background(), MemoryMutationPlanRequest{
		Mutation: MemoryMutationRequest{CommandID: strings.Repeat("c", 64), CommandSigner: operation.PubKey.Hex(), Repository: policy.repository,
			SignedOperation: *operation, Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}},
		SnapshotSigner: snapshotSigner, Current: &current,
	})
	if err != nil || repeated.BundleID != bundle.BundleID || repeated.EntityEvent.ID != bundle.EntityEvent.ID || repeated.ExpectedSnapshotDigest != bundle.ExpectedSnapshotDigest {
		t.Fatalf("same operation did not replan idempotently: repeat=%#v err=%v", repeated, err)
	}
	mismatch := MemoryMutationPlanRequest{Mutation: MemoryMutationRequest{CommandSigner: gonostr.Generate().Public().Hex(), Repository: policy.repository, SignedOperation: *operation,
		Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}}, SnapshotSigner: snapshotSigner}
	if _, err := PlanMemoryMutation(context.Background(), mismatch); err == nil || !strings.Contains(err.Error(), "command signer") {
		t.Fatalf("signer mismatch error=%v", err)
	}
}

func TestPlanMemoryForgetProducesDeletedSnapshot(t *testing.T) {
	operation, policy := testSignedMemoryOperation(t, protocol.MemoryScopePersonal, protocol.MemoryActionForget)
	snapshotSigner, _ := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	bundle, err := PlanMemoryMutation(context.Background(), MemoryMutationPlanRequest{
		Mutation: MemoryMutationRequest{CommandSigner: operation.PubKey.Hex(), Repository: policy.repository, SignedOperation: *operation,
			Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}}, SnapshotSigner: snapshotSigner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResultMemory == nil || !bundle.ResultMemory.Deleted || memoryMutationResult(bundle)["deleted"] != true {
		t.Fatalf("forget result=%#v", bundle.ResultMemory)
	}
}

func TestPrepareIntentRoutesMemoryRPCWithoutResigningOperation(t *testing.T) {
	operation, policy := testSignedMemoryOperation(t, protocol.MemoryScopePersonal, protocol.MemoryActionRemember)
	snapshotSigner, _ := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	bundle, err := PlanMemoryMutation(context.Background(), MemoryMutationPlanRequest{
		Mutation: MemoryMutationRequest{CommandSigner: operation.PubKey.Hex(), Repository: policy.repository, SignedOperation: *operation,
			Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}}, SnapshotSigner: snapshotSigner,
	})
	if err != nil {
		t.Fatal(err)
	}
	preparer := &fixedMemoryPreparer{bundle: bundle}
	params, _ := json.Marshal(map[string]any{"repo_addr": policy.repository, "operation_event": operation})
	request := cascontextvm.Request{JSONRPC: cascontextvm.JSONRPCVersion, ID: json.RawMessage(`"remember"`), Method: "memory/remember", Params: params}
	content, _ := json.Marshal(request)
	now := time.Now().UTC()
	command := &gonostr.Event{ID: testID(219), PubKey: operation.PubKey, Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(now.Unix()), Content: string(content)}
	handler := &Handler{
		Ledger: &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}, MemoryMutations: preparer,
		ACL: map[string]CallerPolicy{operation.PubKey.Hex(): {Roles: []Role{RoleWorker}, Repositories: []string{policy.repository}}}, Audit: discardAudit{},
		DualWrite: &DualWriteConfig{Mode: ModeDualWrite, PolicyReferences: map[string]PolicyReference{policy.repository: {Coordinate: policy.coordinate, EventID: policy.eventID}}},
	}
	prepared, err := handler.PrepareIntent(context.Background(), command, now)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Mutation != MutationMemory || prepared.Bundle.EntityEvent == nil || preparer.request.SignedOperation.ID != operation.ID ||
		prepared.Bundle.Operations[0].Event.ID != operation.ID {
		t.Fatalf("prepared memory intent=%#v request=%#v", prepared, preparer.request)
	}
}

func TestMemoryExecutorCrashResumeProducesStableProofACK(t *testing.T) {
	operation, policy := testSignedMemoryOperation(t, protocol.MemoryScopePersonal, protocol.MemoryActionRemember)
	snapshotSigner, _ := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	bundle, err := PlanMemoryMutation(context.Background(), MemoryMutationPlanRequest{
		Mutation: MemoryMutationRequest{CommandID: strings.Repeat("b", 64), CommandSigner: operation.PubKey.Hex(), Repository: policy.repository,
			SignedOperation: *operation, Policy: PolicyReference{Coordinate: policy.coordinate, EventID: policy.eventID}}, SnapshotSigner: snapshotSigner,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := json.Marshal(memoryMutationResult(bundle))
	bundle.LegacyResult = legacy
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"repo_addr": policy.repository, "operation_event": operation})
	request := cascontextvm.Request{JSONRPC: cascontextvm.JSONRPCVersion, ID: json.RawMessage(`"memory-1"`), Method: "memory/remember", Params: params}
	content, _ := json.Marshal(request)
	command := &gonostr.Event{ID: testID(220), PubKey: operation.PubKey, Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(now.Unix()), Content: string(content)}
	record, _, err := journal.Begin(command, command, false, now)
	if err != nil {
		t.Fatal(err)
	}
	record, err = journal.SaveBundle(record.EventID, bundle, now)
	if err != nil {
		t.Fatal(err)
	}
	publisher := newFakeOrderedPublisher()
	publisher.blockStage = nip34.PublicationStageEntity
	state := &testMemoryState{}
	executor := &MutationExecutor{Journal: journal, Publisher: publisher, MemoryState: state, Handler: &Handler{}, Now: func() time.Time { return now }}
	stopped, response, err := executor.Run(context.Background(), record)
	if err == nil || response != nil || stopped.Phase != CommandMaterialized {
		t.Fatalf("blocked entity phase=%s response=%#v err=%v", stopped.Phase, response, err)
	}
	if state.casCount != 1 || !reflect.DeepEqual(publisher.published, []nip34.PublicationStage{nip34.PublicationStageOperation}) {
		t.Fatalf("pre-entity state cas=%d publications=%v", state.casCount, publisher.published)
	}
	publisher.blockStage = ""
	finished, response, err := executor.Run(context.Background(), stopped)
	if err != nil || response == nil || finished.Phase != CommandAuxiliaryQuorum {
		t.Fatalf("resume phase=%s response=%#v err=%v", finished.Phase, response, err)
	}
	if state.casCount != 1 || !reflect.DeepEqual(publisher.published, []nip34.PublicationStage{nip34.PublicationStageOperation, nip34.PublicationStageEntity}) {
		t.Fatalf("resume state cas=%d publications=%v", state.casCount, publisher.published)
	}
	body := decodeAtomicResponse(t, response)
	if body.Result["memory_id"] != bundle.ResourceID || body.Result["current_operation_id"] != operation.ID.Hex() ||
		body.Result["snapshot_event_id"] != bundle.EntityEvent.ID.Hex() || body.Result["projection_digest"] != bundle.ExpectedSnapshotDigest {
		t.Fatalf("memory proof ACK=%#v", body.Result)
	}
}

func TestMemoryAuthorizationEnforcesOwnershipAndRepositoryRoles(t *testing.T) {
	personal, personalPolicy := testSignedMemoryOperation(t, protocol.MemoryScopePersonal, protocol.MemoryActionRemember)
	params := map[string]any{"repo_addr": personalPolicy.repository, "operation_event": personal}
	caller := personal.PubKey.Hex()
	h := &Handler{ACL: map[string]CallerPolicy{caller: {Roles: []Role{RoleWorker}, Repositories: []string{personalPolicy.repository}}}, Audit: discardAudit{}}
	if err := h.authorize(context.Background(), personal, "memory/remember", params, caller, time.Now()); err != nil {
		t.Fatalf("own personal memory denied: %v", err)
	}

	repositoryOperation, repositoryPolicy := testSignedMemoryOperation(t, protocol.MemoryScopeRepository, protocol.MemoryActionRemember)
	repositoryCaller := repositoryOperation.PubKey.Hex()
	resolver := testMemoryPolicy{decision: MemoryPolicyDecision{Resolution: indexstore.AuthorizationAllowed, PolicyRevision: repositoryPolicy.eventID}}
	for _, test := range []struct {
		role Role
		want bool
	}{{RoleOperator, true}, {RoleMaintainer, true}, {RoleAdmin, false}, {RoleWorker, false}} {
		h := &Handler{MemoryPolicy: resolver,
			ACL: map[string]CallerPolicy{repositoryCaller: {Roles: []Role{test.role}, Repositories: []string{repositoryPolicy.repository}}}, Audit: discardAudit{}}
		err := h.authorize(context.Background(), repositoryOperation, "memory/remember", map[string]any{"repo_addr": repositoryPolicy.repository, "operation_event": repositoryOperation}, repositoryCaller, time.Now())
		if (err == nil) != test.want {
			t.Fatalf("repository role %s allowed=%v err=%v", test.role, err == nil, err)
		}
	}
}

type testMemoryPolicyCoordinates struct {
	repository string
	coordinate string
	eventID    string
}

func testSignedMemoryOperation(t *testing.T, scope protocol.MemoryScope, action protocol.MemoryAction) (*gonostr.Event, testMemoryPolicyCoordinates) {
	t.Helper()
	secret := gonostr.Generate()
	owner := secret.Public().Hex()
	repository := "30617:" + owner + ":memory-rpc"
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + owner + ":" + d
	policyEventID := strings.Repeat("2", 64)
	payload := protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: action, Key: "deployment-facts", Scope: scope, Owner: owner}
	if scope == protocol.MemoryScopeAgent {
		payload.ScopeRef = owner
	}
	if scope == protocol.MemoryScopeTeam {
		payload.ScopeRef = "team-a"
	}
	if scope == protocol.MemoryScopeRepository {
		payload.ScopeRef = repository
	}
	if action == protocol.MemoryActionRemember {
		payload.Title, payload.Body = "Deploy", "Use the canary first"
		payload.Sensitivity = protocol.MemorySensitivityInternal
	}
	payload.MemoryID, err = protocol.MemoryID(repository, payload)
	if err != nil {
		t.Fatal(err)
	}
	value, _ := json.Marshal(payload)
	event, err := nip34.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: repository, Policy: policy, PolicyEventID: policyEventID, Value: value,
	}, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event, testMemoryPolicyCoordinates{repository: repository, coordinate: policy, eventID: policyEventID}
}
