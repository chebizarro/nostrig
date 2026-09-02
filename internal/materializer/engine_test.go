package materializer

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func testCoordinate(t *testing.T) TaskCoordinate {
	t.Helper()
	return TaskCoordinate{Repository: "30617:" + strings.Repeat("a", 64) + ":manifest/repo", TaskID: "task-1"}
}

func testConfig() Config {
	return Config{ProtocolVersion: "3", MaterializerVersion: "work-item-1"}
}

func newTestMaterializer(t *testing.T) *TaskMaterializer {
	t.Helper()
	m, err := NewTask(testCoordinate(t), testConfig())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func allowMutation() AuthorizationDecision {
	return AuthorizationDecision{Outcome: AuthorizationAllow, Capabilities: []AuthorityCapability{CapabilityMutation}}
}

func testEvent(t *testing.T, name string, createdAt int64, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	coordinate := testCoordinate(t)
	if operation.Schema == "" {
		operation.Schema = protocol.SchemaOperationV1
	}
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	if operation.Repository == "" {
		operation.Repository = coordinate.Repository
	}
	// Only the domains the protocol requires a task id for get the default. A
	// project-health operation forbids one, so defaulting it unconditionally
	// would make every such fixture malformed for a reason the test never meant.
	switch operation.Domain {
	case protocol.DomainTask, protocol.DomainComment, protocol.DomainGate:
		if operation.TaskID == "" {
			operation.TaskID = coordinate.TaskID
		}
	}
	if operation.Policy == "" {
		d, err := protocol.EntityDValue(protocol.EntityPolicy, operation.Repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + d
	}
	if operation.PolicyEventID == "" {
		operation.PolicyEventID = idFor("policy").Hex()
	}
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	addresses := append([]string{operation.Repository, operation.Policy}, operation.Targets...)
	tags := gonostr.Tags{
		{protocol.TagSchema, operation.Schema},
		{protocol.TagTopic, operation.Domain.Topic()},
		{protocol.TagOp, string(operation.Op)},
	}
	for _, address := range addresses {
		tags = append(tags, gonostr.Tag{protocol.TagAddress, address})
	}
	return &gonostr.Event{
		ID: idFor(name), PubKey: pubKeyFor("signer"), Kind: gonostr.Kind(protocol.KindOperation),
		CreatedAt: gonostr.Timestamp(createdAt), Tags: tags, Content: string(content),
	}
}

func scalarSetEvent(t *testing.T, name string, createdAt int64, field, raw string, parents ...string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpFieldSet, Field: field, Value: json.RawMessage(raw), Parents: append([]string(nil), parents...),
	})
}

func scalarClearEvent(t *testing.T, name string, createdAt int64, field string, parents ...string) *gonostr.Event {
	t.Helper()
	return testEvent(t, name, createdAt, protocol.Operation{
		Op: protocol.OpFieldClear, Field: field, Parents: append([]string(nil), parents...),
	})
}

func idFor(value string) gonostr.ID {
	digest := sha256.Sum256([]byte("id:" + value))
	return gonostr.ID(digest)
}

func pubKeyFor(value string) gonostr.PubKey {
	digest := sha256.Sum256([]byte("pubkey:" + value))
	return gonostr.PubKey(digest)
}

func snapshotForReducerTest(m *TaskMaterializer) (protocol.TaskCheckpointV3, error) {
	task, err := m.materializedTask()
	if err != nil {
		return protocol.TaskCheckpointV3{}, err
	}
	frontier := m.Frontier()
	policy, policyEventID := m.policyReference()
	return protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: m.coordinate.Repository,
		Policy: policy, PolicyEventID: policyEventID,
		ProtocolVersion: m.config.ProtocolVersion, MaterializerVersion: m.config.MaterializerVersion,
		Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier),
		Task: task, Conflicts: m.checkpointConflicts(),
	}, nil
}

func requireStatus(t *testing.T, result ApplyResult, status ApplyStatus) {
	t.Helper()
	if result.Status != status {
		t.Fatalf("status = %q, want %q; rejection=%#v", result.Status, status, result.Rejection)
	}
}

func requireCode(t *testing.T, result ApplyResult, code RejectionCode) {
	t.Helper()
	requireStatus(t, result, StatusRejected)
	if result.Rejection == nil || result.Rejection.Code != code {
		t.Fatalf("rejection = %#v, want code %q", result.Rejection, code)
	}
}

func TestNewTaskValidatesImmutableConfiguration(t *testing.T) {
	_, err := NewTask(TaskCoordinate{}, testConfig())
	var materializerError *Error
	if !errors.As(err, &materializerError) || materializerError.Code != CodeCoordinateMismatch {
		t.Fatalf("error = %v, want coordinate mismatch", err)
	}
	_, err = NewTask(testCoordinate(t), Config{})
	if !errors.As(err, &materializerError) || materializerError.Code != CodeInvalidValue {
		t.Fatalf("error = %v, want invalid value", err)
	}
}

func TestApplyRejectsInvalidScopeAndCoordinate(t *testing.T) {
	m := newTestMaterializer(t)
	requireCode(t, m.Apply(nil, allowMutation()), CodeInvalidEvent)

	wrongKind := scalarSetEvent(t, "wrong-kind", 1, "title", `"title"`)
	wrongKind.Kind = 1
	requireCode(t, m.Apply(wrongKind, allowMutation()), CodeInvalidEvent)

	wrongTask := scalarSetEvent(t, "wrong-task", 1, "title", `"title"`)
	var operation protocol.Operation
	if err := json.Unmarshal([]byte(wrongTask.Content), &operation); err != nil {
		t.Fatal(err)
	}
	operation.TaskID = "task-2"
	content, _ := json.Marshal(operation)
	wrongTask.Content = string(content)
	requireCode(t, m.Apply(wrongTask, allowMutation()), CodeCoordinateMismatch)

	memoryPayload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: "scope-test", Scope: protocol.MemoryScopePersonal, Owner: pubKeyFor("signer").Hex(),
		Body: "x", Sensitivity: protocol.MemorySensitivityInternal,
	}
	memoryID, err := protocol.MemoryID(testCoordinate(t).Repository, memoryPayload)
	if err != nil {
		t.Fatal(err)
	}
	memoryPayload.MemoryID = memoryID
	memoryValue, err := json.Marshal(memoryPayload)
	if err != nil {
		t.Fatal(err)
	}
	memory := testEvent(t, "memory", 1, protocol.Operation{
		Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend, Value: memoryValue,
	})
	var memoryOperation protocol.Operation
	if err := json.Unmarshal([]byte(memory.Content), &memoryOperation); err != nil {
		t.Fatal(err)
	}
	memoryOperation.TaskID = ""
	memoryContent, err := json.Marshal(memoryOperation)
	if err != nil {
		t.Fatal(err)
	}
	memory.Content = string(memoryContent)
	requireCode(t, m.Apply(memory, allowMutation()), CodeWrongMaterializerScope)
}

func TestApplyRequiresResolvedAuthorizationAndCapabilities(t *testing.T) {
	m := newTestMaterializer(t)
	event := scalarSetEvent(t, "auth", 1, "title", `"title"`)
	requireCode(t, m.Apply(event, AuthorizationDecision{Outcome: AuthorizationUnresolved}), CodeAuthorizationUnresolved)
	requireCode(t, m.Apply(event, AuthorizationDecision{Outcome: AuthorizationDeny, Reason: "policy"}), CodeAuthorizationDenied)

	m = newTestMaterializer(t)
	claim := testEvent(t, "claim", 1, protocol.Operation{
		Op: protocol.OpClaimGrant, Value: json.RawMessage(`{"worker":"agent"}`),
	})
	requireCode(t, m.Apply(claim, allowMutation()), CodeAuthorityMissing)

	m = newTestMaterializer(t)
	unsorted := AuthorizationDecision{Outcome: AuthorizationAllow, Capabilities: []AuthorityCapability{CapabilityMutation, CapabilityCoordination}}
	requireCode(t, m.Apply(scalarSetEvent(t, "unsorted-auth", 1, "title", `"x"`), unsorted), CodeAuthorizationUnresolved)
}

func TestDuplicateAndCollisionHandling(t *testing.T) {
	m := newTestMaterializer(t)
	event := scalarSetEvent(t, "duplicate", 1, "title", `"one"`)
	requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	duplicate := m.Apply(event, allowMutation())
	requireStatus(t, duplicate, StatusApplied)
	if !duplicate.Duplicate || m.StateInfo().AppliedCount != 1 {
		t.Fatalf("duplicate=%v state=%#v", duplicate.Duplicate, m.StateInfo())
	}

	collision := scalarSetEvent(t, "duplicate", 1, "title", `"two"`)
	requireCode(t, m.Apply(collision, allowMutation()), CodeEventIDCollision)

	missingID := idFor("missing").Hex()
	pending := scalarSetEvent(t, "pending-duplicate", 2, "description", `"pending"`, missingID)
	first := m.Apply(pending, allowMutation())
	requireStatus(t, first, StatusPendingParent)
	second := m.Apply(pending, allowMutation())
	requireStatus(t, second, StatusPendingParent)
	if !second.Duplicate || len(m.Pending()) != 1 {
		t.Fatalf("pending duplicate=%v pending=%d", second.Duplicate, len(m.Pending()))
	}
}

func TestViewsAreDefensiveCopies(t *testing.T) {
	m := newTestMaterializer(t)
	left := scalarSetEvent(t, "copy-left", 1, "metadata/key", `"left"`)
	right := scalarSetEvent(t, "copy-right", 2, "metadata/key", `"right"`)
	requireStatus(t, m.Apply(left, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(right, allowMutation()), StatusApplied)

	missing := idFor("copy-missing").Hex()
	pendingEvent := scalarSetEvent(t, "copy-pending", 3, "description", `"later"`, missing)
	requireStatus(t, m.Apply(pendingEvent, allowMutation()), StatusPendingParent)

	frontier := m.Frontier()
	frontier[0] = strings.Repeat("f", 64)
	pending := m.Pending()
	pending[0].MissingParents[0] = strings.Repeat("e", 64)
	pending[0].Context.Operation.Parents[0] = strings.Repeat("d", 64)
	conflicts := m.Conflicts()
	conflicts[0].WinnerValue[0] = 'x'
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Task.Metadata["key"] = "mutated"
	snapshot.Frontier[0] = strings.Repeat("c", 64)
	snapshot.Conflicts[0].WinnerValue[0] = 'y'

	fresh, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Task.Metadata["key"] != "right" || fresh.Frontier[0] == snapshot.Frontier[0] ||
		string(fresh.Conflicts[0].WinnerValue) != `"right"` {
		t.Fatalf("snapshot aliases internal state: %#v", fresh)
	}
	if got := m.Pending()[0].MissingParents[0]; got != missing {
		t.Fatalf("pending missing parent mutated: %s", got)
	}
	if got := m.Frontier()[0]; got == frontier[0] {
		t.Fatalf("frontier mutated: %s", got)
	}
}

func TestSignatureVerificationIsAnUpstreamContract(t *testing.T) {
	m := newTestMaterializer(t)
	event := scalarSetEvent(t, "unsigned", 1, "title", `"unsigned but structurally valid"`)
	// The helper deliberately does not sign the event. The materializer consumes
	// the caller's already-resolved verification/authorization result and does
	// not duplicate cryptographic verification.
	requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
}

func TestSnapshotCarriesDeterministicVersionsAndPolicyReference(t *testing.T) {
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "snapshot", 9, "title", `"task"`)
	requireStatus(t, m.Apply(title, allowMutation()), StatusApplied)
	lifecycle := payloadEvent(t, "snapshot-status", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	requireStatus(t, m.Apply(lifecycle, allowMutation()), StatusApplied)
	snapshot, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Schema != protocol.SchemaTaskCheckpointV3 || snapshot.ProtocolVersion != "3" ||
		snapshot.MaterializerVersion != "work-item-1" || snapshot.Policy == "" || snapshot.PolicyEventID == "" {
		t.Fatalf("unexpected snapshot metadata: %#v", snapshot)
	}
	if snapshot.FrontierDigest != protocol.FrontierDigest(snapshot.Frontier) {
		t.Fatal("frontier digest mismatch")
	}
	if snapshot.CompatibilityRevision == "" {
		t.Fatal("compatibility revision is empty")
	}
	if _, err := protocol.ValidateTaskCheckpointEvent(checkpointValidationEvent(snapshot)); err != nil {
		t.Fatalf("snapshot is not publishable: %v", err)
	}
}

func ExampleTaskMaterializer_Apply() {
	fmt.Println(StatusApplied, StatusPendingParent, StatusRejected)
	// Output: applied pending-parent rejected
}
