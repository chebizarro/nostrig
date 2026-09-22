package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCompileTaskMutationRichScalarsSetAndClear(t *testing.T) {
	tests := []struct {
		name    string
		field   protocol.TaskMutationField
		value   json.RawMessage
		install func(*protocol.TaskStateV3)
	}{
		{name: "estimate points", field: protocol.TaskFieldEstimatePoints, value: json.RawMessage(`8`), install: func(state *protocol.TaskStateV3) { value := int32(8); state.EstimatePoints = &value }},
		{name: "due at", field: protocol.TaskFieldDueAt, value: json.RawMessage(`1700000100`), install: func(state *protocol.TaskStateV3) { value := int64(1700000100); state.DueAt = &value }},
		{name: "expires at", field: protocol.TaskFieldExpiresAt, value: json.RawMessage(`1700000200`), install: func(state *protocol.TaskStateV3) { value := int64(1700000200); state.ExpiresAt = &value }},
		{name: "design", field: protocol.TaskFieldDesign, value: json.RawMessage(`"proposal"`), install: func(state *protocol.TaskStateV3) { state.Design = "proposal" }},
		{name: "pinned", field: protocol.TaskFieldPinned, value: json.RawMessage(`true`), install: func(state *protocol.TaskStateV3) { state.Pinned = true }},
		{name: "hooked", field: protocol.TaskFieldHooked, value: json.RawMessage(`true`), install: func(state *protocol.TaskStateV3) { state.Hooked = true }},
	}
	for _, test := range tests {
		t.Run(test.name+" set", func(t *testing.T) {
			intent := richCompilerIntent()
			intent.ProtocolDelta = &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{Field: test.field, Action: protocol.TaskScalarSet, Value: test.value}}}
			operations, err := CompileTaskMutation(intent)
			if err != nil {
				t.Fatal(err)
			}
			if len(operations) != 1 || operations[0].Op != protocol.OpFieldSet || operations[0].Field != string(test.field) || string(operations[0].Value) != string(test.value) {
				t.Fatalf("set operation = %#v", operations)
			}
		})
		t.Run(test.name+" clear", func(t *testing.T) {
			intent := richCompilerIntent()
			test.install(&intent.Current)
			intent.ProtocolDelta = &TaskProtocolDelta{Scalars: []protocol.TaskScalarMutation{{Field: test.field, Action: protocol.TaskScalarClear}}}
			operations, err := CompileTaskMutation(intent)
			if err != nil {
				t.Fatal(err)
			}
			if len(operations) != 1 || operations[0].Op != protocol.OpFieldClear || operations[0].Field != string(test.field) {
				t.Fatalf("clear operation = %#v", operations)
			}
		})
	}
}

func TestCompileTaskMutationRichSetsUseObservedDots(t *testing.T) {
	intent := richCompilerIntent()
	intent.Current.Skills = []string{"go"}
	intent.Current.SpecIDs = []string{"spec-old"}
	goDot, specDot := strings.Repeat("1", 64), strings.Repeat("2", 64)
	intent.ReplayBasis = richSetBasis(
		richSetBasisEntry{field: "skills", value: "go", elementID: "skill-go", dots: []string{goDot}},
		richSetBasisEntry{field: "spec_ids", value: "spec-old", elementID: "spec-old-id", dots: []string{specDot}},
	)
	intent.ProtocolDelta = &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{
		{Field: protocol.TaskFieldSpecIDs, Adds: []string{"spec-new"}, Removes: []string{"spec-old"}},
		{Field: protocol.TaskFieldSkills, Adds: []string{"rust"}, Removes: []string{"go"}},
	}}
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 4 {
		t.Fatalf("operations = %#v", operations)
	}
	want := []struct {
		op        protocol.OperationName
		field     string
		elementID string
		dots      []string
	}{
		{protocol.OpSetRemove, "skills", "skill-go", []string{goDot}},
		{protocol.OpSetRemove, "spec_ids", "spec-old-id", []string{specDot}},
		{protocol.OpSetAdd, "skills", frozenElementID(t, "set", intent.CommandID, "skills", "rust"), nil},
		{protocol.OpSetAdd, "spec_ids", frozenElementID(t, "set", intent.CommandID, "spec_ids", "spec-new"), nil},
	}
	for index, expected := range want {
		operation := operations[index]
		if operation.Op != expected.op || operation.Field != expected.field || operation.ElementID != expected.elementID || !reflect.DeepEqual(operation.ObservedAdds, expected.dots) {
			t.Fatalf("operation %d = %#v, want %#v", index, operation, expected)
		}
	}

	missing := richCompilerIntent()
	missing.Current.Skills = []string{"go"}
	missing.ProtocolDelta = &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldSkills, Removes: []string{"go"}}}}
	if _, err := CompileTaskMutation(missing); err == nil || !strings.Contains(err.Error(), "without replay-basis add provenance") {
		t.Fatalf("missing provenance error = %v", err)
	}

	absent := richCompilerIntent()
	absent.ProtocolDelta = &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldSkills, Removes: []string{"missing"}}}}
	operations, err = CompileTaskMutation(absent)
	if err != nil || len(operations) != 0 {
		t.Fatalf("absent remove operations=%#v err=%v", operations, err)
	}
}

func TestCompileTaskMutationRichSetReplacementAndDuplicateMark(t *testing.T) {
	intent := richCompilerIntent()
	intent.Current.Skills = []string{"go", "legacy"}
	goDot, legacyDot := strings.Repeat("1", 64), strings.Repeat("2", 64)
	intent.ReplayBasis = richSetBasis(
		richSetBasisEntry{field: "skills", value: "go", elementID: "go", dots: []string{goDot}},
		richSetBasisEntry{field: "skills", value: "legacy", elementID: "legacy", dots: []string{legacyDot}},
	)
	replacement := []string{"go", "rust"}
	intent.ProtocolDelta = &TaskProtocolDelta{Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldSkills, Set: &replacement}}}
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 2 || operations[0].Op != protocol.OpSetRemove || operations[0].ElementID != "legacy" || operations[1].Op != protocol.OpSetAdd || string(operations[1].Value) != `"rust"` {
		t.Fatalf("replacement operations = %#v", operations)
	}

	duplicate := richCompilerIntent()
	duplicate.ProtocolDelta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{Action: TaskLifecycleActionDuplicate, RelatedTaskID: "task-original"}}
	operations, err = CompileTaskMutation(duplicate)
	if err != nil || len(operations) != 1 || operations[0].Op != protocol.OpFieldSet || operations[0].Field != "duplicate_of" || string(operations[0].Value) != `"task-original"` {
		t.Fatalf("duplicate mark operations=%#v err=%v", operations, err)
	}
	duplicate.Current.DuplicateOf = "task-original"
	operations, err = CompileTaskMutation(duplicate)
	if err != nil || len(operations) != 0 {
		t.Fatalf("duplicate retry operations=%#v err=%v", operations, err)
	}
	duplicate.Current.DuplicateOf = "task-other"
	_, err = CompileTaskMutation(duplicate)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "duplicate_target_conflict" {
		t.Fatalf("duplicate conflict=%#v err=%v", conflict, err)
	}
}

func TestCompileTaskMutationRichDeltaIsCanonicalAndOrdered(t *testing.T) {
	left := richCompilerIntent()
	left.Desired.Title = "Changed"
	left.Current.Skills = []string{"old-b", "old-a"}
	left.Current.SpecIDs = []string{"spec-old"}
	left.ReplayBasis = richSetBasis(
		richSetBasisEntry{field: "skills", value: "old-a", elementID: "a", dots: []string{strings.Repeat("1", 64)}},
		richSetBasisEntry{field: "skills", value: "old-b", elementID: "b", dots: []string{strings.Repeat("2", 64)}},
		richSetBasisEntry{field: "spec_ids", value: "spec-old", elementID: "c", dots: []string{strings.Repeat("3", 64)}},
	)
	left.ProtocolDelta = &TaskProtocolDelta{
		Scalars: []protocol.TaskScalarMutation{
			{Field: protocol.TaskFieldPinned, Action: protocol.TaskScalarSet, Value: json.RawMessage(`true`)},
			{Field: protocol.TaskFieldDesign, Action: protocol.TaskScalarSet, Value: json.RawMessage(`"proposal"`)},
		},
		Sets: []protocol.TaskStringSetMutation{
			{Field: protocol.TaskFieldSpecIDs, Removes: []string{"spec-old"}, Adds: []string{"spec-new"}},
			{Field: protocol.TaskFieldSkills, Removes: []string{"old-b", "old-a"}, Adds: []string{"rust", "go"}},
		},
		Lifecycle: &TaskLifecycleMutation{Action: materializer.LifecycleActionArchive},
		Delete:    &TaskDeleteMutation{Action: TaskDeleteSoft, Reason: "obsolete"},
	}
	right := left
	right.ProtocolDelta = &TaskProtocolDelta{
		Scalars: []protocol.TaskScalarMutation{
			{Field: protocol.TaskFieldDesign, Action: protocol.TaskScalarSet, Value: json.RawMessage("  \"proposal\" ")},
			{Field: protocol.TaskFieldPinned, Action: protocol.TaskScalarSet, Value: json.RawMessage(`true`)},
		},
		Sets: []protocol.TaskStringSetMutation{
			{Field: protocol.TaskFieldSkills, Adds: []string{"go"}, Removes: []string{"old-a"}},
			{Field: protocol.TaskFieldSpecIDs, Adds: []string{"spec-new"}, Removes: []string{"spec-old"}},
			{Field: protocol.TaskFieldSkills, Adds: []string{"rust"}, Removes: []string{"old-b"}},
		},
		Lifecycle: &TaskLifecycleMutation{Action: materializer.LifecycleActionArchive},
		Delete:    &TaskDeleteMutation{Action: TaskDeleteSoft, Reason: "obsolete"},
	}
	first, err := CompileTaskMutation(left)
	if err != nil {
		t.Fatal(err)
	}
	second, err := CompileTaskMutation(right)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("permuted rich deltas changed operations\n%s\n%s", firstJSON, secondJSON)
	}
	var got []string
	for _, operation := range first {
		got = append(got, string(operation.Op)+":"+operation.Field+":"+operation.ElementID)
	}
	want := []string{
		"field/set:title:",
		"field/set:design:",
		"field/set:pinned:",
		"set/remove:skills:a",
		"set/remove:skills:b",
		"set/remove:spec_ids:c",
		"set/add:skills:" + frozenElementID(t, "set", left.CommandID, "skills", "go"),
		"set/add:skills:" + frozenElementID(t, "set", left.CommandID, "skills", "rust"),
		"set/add:spec_ids:" + frozenElementID(t, "set", left.CommandID, "spec_ids", "spec-new"),
		"lifecycle/transition::",
		"delete/soft::",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("operation order = %#v, want %#v", got, want)
	}
}

func TestCompileTaskMutationRichNoOpsAndConflicts(t *testing.T) {
	intent := richCompilerIntent()
	intent.Current.Design = "proposal"
	intent.Current.Pinned = true
	intent.Current.Skills = []string{"go"}
	intent.ProtocolDelta = &TaskProtocolDelta{
		Scalars: []protocol.TaskScalarMutation{
			{Field: protocol.TaskFieldDesign, Action: protocol.TaskScalarSet, Value: json.RawMessage(`"proposal"`)},
			{Field: protocol.TaskFieldPinned, Action: protocol.TaskScalarSet, Value: json.RawMessage(`true`)},
			{Field: protocol.TaskFieldHooked, Action: protocol.TaskScalarSet, Value: json.RawMessage(`false`)},
		},
		Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldSkills, Adds: []string{"go"}, Removes: []string{"missing"}}},
	}
	operations, err := CompileTaskMutation(intent)
	if err != nil || len(operations) != 0 {
		t.Fatalf("retry operations=%#v err=%v", operations, err)
	}

	for _, test := range []struct {
		name     string
		action   materializer.LifecycleAction
		status   string
		category protocol.StatusCategory
		install  func(*protocol.TaskStateV3)
		reason   string
	}{
		{name: "duplicate", action: materializer.LifecycleActionDuplicateMerge, status: "duplicate", category: protocol.StatusCanceled, install: func(state *protocol.TaskStateV3) {
			state.Status, state.StatusCategory, state.DuplicateOf = "duplicate", protocol.StatusCanceled, "task-existing"
		}, reason: "duplicate_target_conflict"},
		{name: "supersede", action: materializer.LifecycleActionSupersede, status: "superseded", category: protocol.StatusCanceled, install: func(state *protocol.TaskStateV3) {
			state.Status, state.StatusCategory, state.SupersededBy = "superseded", protocol.StatusCanceled, "task-existing"
		}, reason: "supersede_target_conflict"},
	} {
		t.Run(test.name, func(t *testing.T) {
			same := richCompilerIntent()
			test.install(&same.Current)
			same.ProtocolDelta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{Action: test.action, Status: test.status, StatusCategory: test.category, RelatedTaskID: "task-existing"}}
			operations, err := CompileTaskMutation(same)
			if err != nil || len(operations) != 0 {
				t.Fatalf("same-target retry operations=%#v err=%v", operations, err)
			}
			same.ProtocolDelta.Lifecycle.RelatedTaskID = "task-different"
			_, err = CompileTaskMutation(same)
			var conflict *ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != test.reason {
				t.Fatalf("different-target conflict = %#v (%v)", conflict, err)
			}
		})
	}

	deletedAt := int64(1)
	soft := richCompilerIntent()
	soft.Current.DeletedAt = &deletedAt
	soft.ProtocolDelta = &TaskProtocolDelta{Delete: &TaskDeleteMutation{Action: TaskDeleteSoft}}
	restore := richCompilerIntent()
	restore.ProtocolDelta = &TaskProtocolDelta{Delete: &TaskDeleteMutation{Action: TaskDeleteRestore}}
	purge := richCompilerIntent()
	purge.Current.Status, purge.Current.StatusCategory = "purged", protocol.StatusCanceled
	purge.Desired.Status = beadspb.Status_STATUS_CLOSED
	purge.ProtocolDelta = &TaskProtocolDelta{Delete: &TaskDeleteMutation{Action: TaskDeletePurge, Reason: "retention elapsed"}}
	for name, candidate := range map[string]TaskMutationIntent{"soft": soft, "restore": restore, "purge": purge} {
		operations, err := CompileTaskMutation(candidate)
		if err != nil || len(operations) != 0 {
			t.Fatalf("%s retry operations=%#v err=%v", name, operations, err)
		}
	}
}

func TestCompileTaskMutationRichSchemaRejectsUnknowns(t *testing.T) {
	for name, delta := range map[string]*TaskProtocolDelta{
		"field":            {Scalars: []protocol.TaskScalarMutation{{Field: "mystery", Action: protocol.TaskScalarSet, Value: json.RawMessage(`1`)}}},
		"scalar action":    {Scalars: []protocol.TaskScalarMutation{{Field: protocol.TaskFieldPinned, Action: "toggle", Value: json.RawMessage(`true`)}}},
		"set field":        {Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldPinned, Adds: []string{"x"}}}},
		"lifecycle empty":  {Lifecycle: &TaskLifecycleMutation{}},
		"lifecycle action": {Lifecycle: &TaskLifecycleMutation{Action: "teleport"}},
		"delete action":    {Delete: &TaskDeleteMutation{Action: "erase"}},
	} {
		t.Run(name, func(t *testing.T) {
			intent := richCompilerIntent()
			intent.ProtocolDelta = delta
			if _, err := CompileTaskMutation(intent); err == nil {
				t.Fatal("invalid rich delta was accepted")
			}
		})
	}
}

func TestPlanTaskMutationRichOnlyKeepsV2RevisionAndCloneEvents(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "rich-test"}
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()), Config: config, Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	intent := compilerIntent(base.ResultIssue)
	intent.Import = nil
	intent.ReplayBasis = &base.ResultReplayBasis
	intent.ProtocolDelta = &TaskProtocolDelta{
		Scalars: []protocol.TaskScalarMutation{
			{Field: protocol.TaskFieldEstimatePoints, Action: protocol.TaskScalarSet, Value: json.RawMessage(`13`)},
			{Field: protocol.TaskFieldDesign, Action: protocol.TaskScalarSet, Value: json.RawMessage(`"rich design"`)},
		},
		Sets: []protocol.TaskStringSetMutation{{Field: protocol.TaskFieldSkills, Adds: []string{"go"}}},
	}
	continued, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: intent, Config: config, Signer: signer, Authorization: allowA1Mutation(),
		CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if continued.Unchanged || len(continued.Operations) != 3 {
		t.Fatalf("rich-only bundle = %#v", continued)
	}
	if continued.CompatibilityRevision != base.CompatibilityRevision {
		t.Fatalf("rich-only mutation changed V2 revision %s -> %s", base.CompatibilityRevision, continued.CompatibilityRevision)
	}
	state := continued.ResultCheckpoint.Task
	if state.EstimatePoints == nil || *state.EstimatePoints != 13 || state.Design != "rich design" || !reflect.DeepEqual(state.Skills, []string{"go"}) {
		t.Fatalf("rich result checkpoint = %#v", state)
	}
	cloned := cloneMutationBundle(continued)
	if cloned == nil || len(cloned.Operations) != len(continued.Operations) || cloned.CheckpointEvent == nil || cloned.CompatibilityEvent == nil {
		t.Fatalf("cloned bundle lost signed events: %#v", cloned)
	}
	for index := range continued.Operations {
		if cloned.Operations[index].Event.ID != continued.Operations[index].Event.ID || cloned.Operations[index].Event.Sig != continued.Operations[index].Event.Sig {
			t.Fatalf("cloned operation %d lost identity/signature", index)
		}
	}
	if cloned.CheckpointEvent.ID != continued.CheckpointEvent.ID || cloned.CheckpointEvent.Sig != continued.CheckpointEvent.Sig || cloned.CompatibilityEvent.ID != continued.CompatibilityEvent.ID || cloned.CompatibilityEvent.Sig != continued.CompatibilityEvent.Sig {
		t.Fatal("cloned bundle changed checkpoint or compatibility event")
	}
}

func TestPlanTaskMutationTypedDeferIsSoleLifecycleAndProjectsDeferred(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "rich-test"}
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(compilerTestIssue()), Config: config, Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	deferUntil := time.Unix(1_700_000_100, 0).Unix()
	intent := compilerIntent(base.ResultIssue)
	intent.Import = nil
	intent.ReplayBasis = &base.ResultReplayBasis
	intent.Desired.Status = beadspb.Status_STATUS_DEFERRED
	intent.ProtocolDelta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{
		Action: materializer.LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, DeferUntil: &deferUntil,
	}}
	continued, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: intent, Config: config, Signer: signer, Authorization: allowA1Mutation(),
		CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	lifecycleCount := 0
	for _, operation := range continued.Operations {
		parsed, err := protocol.ValidateOperationEvent(&operation.Event)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Op == protocol.OpLifecycleTransition {
			lifecycleCount++
			var payload materializer.LifecycleTransitionPayload
			if err := json.Unmarshal(parsed.Value, &payload); err != nil || payload.Action != materializer.LifecycleActionDefer {
				t.Fatalf("typed lifecycle payload=%#v err=%v", payload, err)
			}
		}
	}
	if lifecycleCount != 1 || continued.ResultCheckpoint.Task.Status != "deferred" || continued.ResultIssue.Status != beadspb.Status_STATUS_DEFERRED {
		t.Fatalf("defer bundle lifecycle=%d checkpoint=%#v issue=%#v", lifecycleCount, continued.ResultCheckpoint.Task, continued.ResultIssue)
	}
}

type richSetBasisEntry struct {
	field, value, elementID string
	dots                    []string
}

func richSetBasis(entries ...richSetBasisEntry) *materializer.ReplayBasis {
	basis := &materializer.ReplayBasis{}
	for _, entry := range entries {
		for _, dot := range entry.dots {
			value, _ := json.Marshal(entry.value)
			basis.Nodes = append(basis.Nodes, materializer.ReplayNode{Context: materializer.OperationContext{
				EventID:   dot,
				Operation: protocol.Operation{Op: protocol.OpSetAdd, Field: entry.field, ElementID: entry.elementID, Value: value},
			}})
		}
	}
	return basis
}

func richCompilerIntent() TaskMutationIntent {
	intent := compilerIntent(compilerTestIssue())
	priority := int32(2)
	created := int64(1_699_999_000)
	intent.Import = nil
	intent.Current = protocol.TaskStateV3{
		ID: intent.Desired.Id, Title: intent.Desired.Title, Description: intent.Desired.Description,
		Status: "open", StatusCategory: protocol.StatusUnstarted, Priority: &priority,
		CreatedAt: &created, Repository: intent.Repository,
	}
	return intent
}
