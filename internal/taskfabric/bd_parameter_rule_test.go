package taskfabric_test

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// bdRuleRepository is a real repository coordinate, because bd create mints its
// canonical ID from one.
const bdRuleRepository = "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:fleet-planning"

// bdEmission is one parameter map the bd surface can put on the wire, named by
// the command that produces it and addressed to a stable CLI operation.
type bdEmission struct {
	command   string
	operation string
	params    map[string]any
}

// The class-level rule: every parameter the bd surface can emit must be
// declared by the descriptor of the method it is addressed to.
//
// The rule exists because two bugs of this exact shape have now been found by
// reading code rather than by any test. `bd create --id` sent the requested
// display alias as `preferred_alias` (nostrig-8va), and `bd create/update
// --parent` sent `parent_id`, `bd update --type/--acceptance` sent fields the
// update handler never read, and `bd update --due ''` sent `clear_due_at`
// (nostrig-j1c). Every one of them was signed, published, acknowledged as a
// success, and dropped: a parameter no method reads is indistinguishable, from
// the caller's side, from a flag that worked.
//
// The descriptor is the only authoritative statement of what a method reads, so
// declaration is the check. Where a handler genuinely reads a parameter the
// descriptor omitted, the fix is to declare it -- never to delete the reader.
//
// The converse rule is asserted immediately below, over the same table.
func TestEveryParameterTheBDSurfaceEmitsIsDeclaredByItsMethod(t *testing.T) {
	descriptors := make(map[string]taskfabric.MethodDescriptor)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		descriptors[descriptor.Name] = descriptor
	}
	for _, emission := range bdTaskEmissions(t) {
		method, ok := taskfabric.MethodNameForCLIOperation(emission.operation)
		if !ok {
			t.Errorf("%s: operation %q is not registered", emission.command, emission.operation)
			continue
		}
		descriptor, ok := descriptors[method]
		if !ok {
			t.Errorf("%s: operation %q resolved to unknown method %q", emission.command, emission.operation, method)
			continue
		}
		declared := make(map[string]struct{}, len(descriptor.Parameters.Required)+len(descriptor.Parameters.Optional))
		for _, name := range append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...) {
			declared[name] = struct{}{}
		}
		for _, name := range sortedKeys(emission.params) {
			if _, ok := declared[name]; !ok {
				t.Errorf("%s emits %q, which %s does not declare: the coordinator reads it nowhere, so the flag that produced it is accepted and dropped",
					emission.command, name, method)
			}
		}
	}
}

// The converse: every parameter a method requires must be emitted by the bd
// surface that addresses it.
//
// The two directions fail in opposite ways and both fail silently from the
// caller's side. A parameter that is emitted but not declared is dropped; a
// parameter that is required but not emitted is a request the coordinator
// refuses for a reason the caller has no flag to fix. `bd create` sent neither
// `repo_addr` nor `task_id` and every create was refused (nostrig-br5); `bd
// undefer` sent no `status` and every undeferral was refused (nostrig-cbm).
// Both were invisible to a corpus whose mutation steps are dry runs, because a
// dry run builds the request and never has it authorized.
//
// Neither direction sees a parameter sent under the right name in the wrong
// shape, because a descriptor states names and not value types: `bd defer` sent
// Unix seconds where `defer_until` is an RFC3339 string, and was refused just as
// silently (nostrig-cbm). That third form is caught by executing the mutations
// against the coordinator instead of rendering them -- see
// TestUndeferIsAcceptedWithTheDestinationBDSends and
// TestDueDateIsAcceptedInTheFormBDSends.
func TestEveryParameterAMethodRequiresIsEmittedByItsBDSurface(t *testing.T) {
	descriptors := make(map[string]taskfabric.MethodDescriptor)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		descriptors[descriptor.Name] = descriptor
	}
	for _, emission := range bdTaskEmissions(t) {
		method, ok := taskfabric.MethodNameForCLIOperation(emission.operation)
		if !ok {
			t.Errorf("%s: operation %q is not registered", emission.command, emission.operation)
			continue
		}
		for _, name := range descriptors[method].Parameters.Required {
			if _, present := emission.params[name]; !present {
				t.Errorf("%s emits no %q, which %s requires: the coordinator refuses the request, and no flag the caller has can supply it",
					emission.command, name, method)
			}
		}
	}
}

// A rule only holds over the surface it is applied to, so the emission table
// has to be complete. Every cataloged bd mutation is either rendered above or
// named here as travelling by a pre-signed operation event, whose wire
// parameters the corpus rule test asserts instead.
func TestTheBDEmissionTableCoversEveryCatalogedMutation(t *testing.T) {
	rendered := make(map[string]bool)
	for _, emission := range bdTaskEmissions(t) {
		rendered[emission.operation] = true
	}
	preSigned := map[string]bool{
		"memory-remember": true, "memory-forget": true,
		"memory-list": true, "memory-recall": true, "memory-prime": true,
		"molecule-pour": true, "beads-import-plan": true, "beads-import-apply": true,
	}
	for _, operation := range bdcompat.Catalog().MutationOperations() {
		if preSigned[operation] || rendered[operation] {
			continue
		}
		t.Errorf("cataloged mutation %q is emitted by no entry in the bd emission table, so the parameter-declaration rule never sees it", operation)
	}
}

// bdTaskEmissions renders the maximal bd task surface through the same
// renderers the command tree uses.
//
// Mutually exclusive flag combinations are rendered as separate emissions
// rather than merged, so a parameter that only appears on one branch -- the
// requested alias, a cleared due date -- is still covered.
func bdTaskEmissions(t *testing.T) []bdEmission {
	t.Helper()
	at := time.Unix(1767225600, 0).UTC()
	due := at.Format(time.RFC3339)

	createFields := func(args bdcompat.CreateArgs) map[string]any {
		t.Helper()
		fields, err := args.Fields()
		if err != nil {
			t.Fatalf("bd create fields: %v", err)
		}
		params, err := bdcompat.CreateParams(bdcompat.CreateRequest{Repository: bdRuleRepository, Fields: fields, At: at})
		if err != nil {
			t.Fatalf("bd create params: %v", err)
		}
		return params
	}
	taskFields := func(command string, fields map[string]any, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatalf("%s fields: %v", command, err)
		}
		params, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
			TaskID: "task-1", BaseEventID: "base-event", Fields: fields,
		})
		if err != nil {
			t.Fatalf("%s params: %v", command, err)
		}
		return params
	}
	updateFields := func(args bdcompat.UpdateArgs) map[string]any {
		t.Helper()
		fields, err := args.Fields()
		return taskFields("bd update", fields, err)
	}
	lifecycle := func(command, operation string, fields map[string]any) bdEmission {
		return bdEmission{command: command, operation: operation, params: taskFields(command, fields, nil)}
	}

	// Every create flag except --id, which cannot be combined with --parent.
	fullCreate := bdcompat.CreateArgs{
		Title: "title", Description: "description", Status: "open", Priority: "P1",
		IssueType: "task", Assignee: "assignee", Parent: "bd-a3f8",
		Labels: []string{"label"}, Due: due, Estimate: 3, EstimateSet: true,
		Design: "design", Acceptance: "acceptance",
	}
	aliasedCreate := fullCreate
	aliasedCreate.Parent, aliasedCreate.ID = "", "bd-b4c9"

	// Every update flag, with the two clearing branches an empty value takes.
	fullUpdate := bdcompat.UpdateArgs{
		Title: "title", TitleSet: true, Description: "description", DescriptionSet: true,
		Status: "blocked", Priority: "P1", IssueType: "bug",
		Assignee: "assignee", AssigneeSet: true, Parent: "bd-a3f8", ParentSet: true,
		AddLabels: []string{"add"}, RemoveLabels: []string{"remove"},
		Due: due, DueSet: true, Estimate: 5, EstimateSet: true,
		Design: "design", DesignSet: true, Acceptance: "acceptance", AcceptanceSet: true,
		Notes: "notes", NotesSet: true,
	}
	clearingUpdate := bdcompat.UpdateArgs{
		DueSet: true, Due: "", DesignSet: true, Design: "",
		AssigneeSet: true, Assignee: "", ParentSet: true, Parent: "",
	}

	edge, err := cliapp.NormalizeEdge(cliapp.EdgeSpec{Target: "task-2", Type: "blocks"})
	if err != nil {
		t.Fatalf("bd dep add edge: %v", err)
	}
	depAdd, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
		TaskID: "task-1", BaseEventID: "base-event", AddEdges: []map[string]any{edge},
	})
	if err != nil {
		t.Fatalf("bd dep add params: %v", err)
	}
	depRemove, err := cliapp.TaskParams(cliapp.TaskMutationRequest{
		TaskID: "task-1", BaseEventID: "base-event", RemoveEdges: []string{"edge-1"},
	})
	if err != nil {
		t.Fatalf("bd dep remove params: %v", err)
	}
	comment, err := cliapp.CommentParams(cliapp.CommentMutationRequest{
		TaskID: "task-1", BaseEventID: "base-event", Body: "body", Format: "markdown", ParentID: "comment-1",
	})
	if err != nil {
		t.Fatalf("bd comment add params: %v", err)
	}
	note, err := cliapp.CommentParams(cliapp.CommentMutationRequest{
		TaskID: "task-1", BaseEventID: "base-event", Body: "body", Format: "markdown",
	})
	if err != nil {
		t.Fatalf("bd note params: %v", err)
	}

	deferFields, err := bdcompat.LifecycleArgs{Until: due}.DeferFields()
	if err != nil {
		t.Fatalf("bd defer fields: %v", err)
	}
	undeferFields, err := bdcompat.LifecycleArgs{}.UndeferFields()
	if err != nil {
		t.Fatalf("bd undefer fields: %v", err)
	}
	undeferToStarted, err := bdcompat.LifecycleArgs{Status: "in_progress"}.UndeferFields()
	if err != nil {
		t.Fatalf("bd undefer --status fields: %v", err)
	}
	purgeFields, err := bdcompat.LifecycleArgs{Reason: "reason"}.PurgeFields()
	if err != nil {
		t.Fatalf("bd purge fields: %v", err)
	}

	return []bdEmission{
		{command: "bd create", operation: cliapp.OpTaskCreate, params: createFields(fullCreate)},
		{command: "bd create --id", operation: cliapp.OpTaskCreate, params: createFields(aliasedCreate)},
		{command: "bd update", operation: cliapp.OpTaskUpdate, params: updateFields(fullUpdate)},
		{command: "bd update (clearing)", operation: cliapp.OpTaskUpdate, params: updateFields(clearingUpdate)},
		{command: "bd dep add", operation: cliapp.OpTaskUpdate, params: depAdd},
		{command: "bd dep remove", operation: cliapp.OpTaskUpdate, params: depRemove},
		{command: "bd claim", operation: cliapp.OpTaskClaim, params: taskFields("bd claim", nil, nil)},
		lifecycle("bd close", cliapp.OpTaskClose, bdcompat.LifecycleArgs{Reason: "reason"}.CloseFields()),
		lifecycle("bd defer", cliapp.OpTaskDefer, deferFields),
		lifecycle("bd undefer", cliapp.OpTaskUndefer, undeferFields),
		lifecycle("bd undefer --status", cliapp.OpTaskUndefer, undeferToStarted),
		lifecycle("bd reopen", cliapp.OpTaskReopen, nil),
		lifecycle("bd delete", cliapp.OpTaskDelete, nil),
		lifecycle("bd restore", cliapp.OpTaskRestore, nil),
		lifecycle("bd purge", cliapp.OpTaskPurge, purgeFields),
		lifecycle("bd pin", bdcompat.PinOperation(false), nil),
		lifecycle("bd pin --off", bdcompat.PinOperation(true), nil),
		lifecycle("bd hook", bdcompat.HookOperation(false), nil),
		lifecycle("bd hook --off", bdcompat.HookOperation(true), nil),
		// bd supersede resolves the superseding task to a revision and links
		// both halves; the shape is restated here because the command tree
		// lives in package main. The corpus rule test asserts the real wire
		// request, so a drift between the two is caught there.
		{command: "bd supersede", operation: cliapp.OpTaskSupersede, params: taskFields("bd supersede", map[string]any{
			"replacement_task_id": "task-2", "replacement_base_event_id": "replacement-event",
		}, nil)},
		{command: "bd comment add", operation: cliapp.OpTaskCommentAdd, params: comment},
		{command: "bd note", operation: cliapp.OpTaskNoteAdd, params: note},
	}
}

func sortedKeys(params map[string]any) []string {
	out := make([]string, 0, len(params))
	for key := range params {
		out = append(out, strings.TrimSpace(key))
	}
	sort.Strings(out)
	return out
}
