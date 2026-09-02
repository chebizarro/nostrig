package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// hierarchyUpdateHandler is an update-capable handler whose hierarchy
// coordinator owns an index holding one epic and one ordinary task, because a
// parent change is validated against indexed state rather than against the
// compatibility projection.
func hierarchyUpdateHandler(t *testing.T) (*Handler, *memoryLedger) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/coordinator.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	epic := protocol.TaskStateV3{
		ID: "task-epic", Repository: "30617:owner:repo", IssueType: "epic",
		Aliases:  []string{"bd-epic1"},
		Metadata: map[string]string{protocol.DisplayAliasMetadataKey: "bd-epic1"},
	}
	child := protocol.TaskStateV3{ID: "task-child", Repository: "30617:owner:repo", IssueType: "task"}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		generation := indexstore.GenerationRecord{
			Repository: "30617:owner:repo", GenerationID: "generation", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation")),
		}
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		for _, state := range []protocol.TaskStateV3{epic, child} {
			if _, err := tx.ReplaceTaskProjection(ctx, hierarchyCoordinatorRecord(t, "generation", state), 0); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, "30617:owner:repo", "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	ledger := &memoryLedger{
		tasks: map[string]*beadspb.Issue{
			"task-child": {Id: "task-child", Title: "child", Status: beadspb.Status_STATUS_OPEN, IssueType: "task", Repository: "30617:owner:repo", Metadata: servedBy("30617:owner:repo")},
			"task-epic":  {Id: "task-epic", Title: "epic", Status: beadspb.Status_STATUS_OPEN, IssueType: "epic", Repository: "30617:owner:repo", Metadata: servedBy("30617:owner:repo")},
		},
		taskEventIDs: map[string]string{"task-child": "child-event", "task-epic": "epic-event"},
		queues:       map[string][]string{},
	}
	handler := testHandler(ledger)
	handler.Hierarchy = IndexStoreHierarchyCoordinator{Store: store}
	return handler, ledger
}

func updateTask(t *testing.T, handler *Handler, params map[string]any, event byte, at int64) *gonostr.Event {
	t.Helper()
	intent, err := nip34.BuildContextVMCommand("task/update", "server", params, time.Unix(at, 0))
	if err != nil {
		t.Fatal(err)
	}
	intent.ID, intent.PubKey = testID(event), testPubKey(1)
	response, err := handler.HandleIntent(context.Background(), intent, time.Unix(at+1, 0))
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	return response
}

// bd update --parent must move the task, and detach it when it is cleared.
//
// This is the regression for nostrig-j1c: the flag was rendered as `parent_id`,
// a name no method reads as an input, so the update succeeded and the task
// stayed exactly where it was. The assertion is on both the compatibility
// projection and the V3 scalar, because a parent that reached only one of them
// would be a hierarchy the two halves disagree about.
func TestTaskUpdateMovesATaskUnderItsRequestedParent(t *testing.T) {
	handler, ledger := hierarchyUpdateHandler(t)
	if body := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-child", "base_event_id": "child-event",
		"repo_addr": "30617:owner:repo", "parent": "bd-epic1",
	}, 1, 10)); body != "" {
		t.Fatalf("the update was refused: %s", body)
	}
	if moved := ledger.tasks["task-child"]; moved == nil || moved.Epic != "task-epic" {
		t.Fatalf("the task was not moved under its parent: %#v", moved)
	}
	if value, action := deltaScalar(ledger.lastProtocolDelta, protocol.TaskFieldParentID); action != protocol.TaskScalarSet || value != `"task-epic"` {
		t.Fatalf("V3 parent scalar = %q %q, want a set naming the canonical parent", action, value)
	}

	if body := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-child", "base_event_id": ledger.taskEventIDs["task-child"],
		"repo_addr": "30617:owner:repo", "parent": "",
	}, 2, 20)); body != "" {
		t.Fatalf("the detaching update was refused: %s", body)
	}
	if detached := ledger.tasks["task-child"]; detached == nil || detached.Epic != "" {
		t.Fatalf("an explicitly empty parent did not detach the task: %#v", detached)
	}
	if _, action := deltaScalar(ledger.lastProtocolDelta, protocol.TaskFieldParentID); action != protocol.TaskScalarClear {
		t.Fatalf("V3 parent scalar action = %q, want a clear", action)
	}
}

// bd create --parent has the same history and the same fix: the requested
// parent must reach the hierarchy machinery, not a name beside it.
func TestTaskCreatePlacesANewTaskUnderItsRequestedParent(t *testing.T) {
	handler, ledger := hierarchyUpdateHandler(t)
	intent, err := nip34.BuildContextVMCommand("task/create", "server", map[string]any{
		"task_id": "task-new", "title": "new", "repo_addr": "30617:owner:repo", "parent": "bd-epic1",
	}, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	intent.ID, intent.PubKey = testID(9), testPubKey(1)
	response, err := handler.HandleIntent(context.Background(), intent, time.Unix(11, 0))
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if body := aliasResponseError(t, response); body != "" {
		t.Fatalf("the create was refused: %s", body)
	}
	if created := ledger.tasks["task-new"]; created == nil || created.Epic != "task-epic" {
		t.Fatalf("the new task was not placed under its parent: %#v", created)
	}
	if value, action := deltaScalar(ledger.lastProtocolDelta, protocol.TaskFieldParentID); action != protocol.TaskScalarSet || value != `"task-epic"` {
		t.Fatalf("V3 parent scalar = %q %q, want a set naming the canonical parent", action, value)
	}
}

// The parent a bd flag names goes through the same preflight every other parent
// change does, so a move that would create a cycle is refused rather than
// recorded.
func TestTaskUpdateRefusesAParentThatWouldCycle(t *testing.T) {
	handler, ledger := hierarchyUpdateHandler(t)
	refusal := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-epic", "base_event_id": "epic-event",
		"repo_addr": "30617:owner:repo", "parent": "bd-epic1",
	}, 1, 10))
	if refusal == "" {
		t.Fatal("a task was allowed to parent itself")
	}
	if !strings.Contains(strings.ToLower(refusal), "cycle") {
		t.Fatalf("refusal = %q, want a hierarchy cycle", refusal)
	}
	if ledger.tasks["task-epic"].Epic != "" {
		t.Fatal("the refused move was still recorded")
	}
}

// A non-epic parent is refused for the same reason a create is: the epic rule
// is the hierarchy's, not the create path's.
func TestTaskUpdateRefusesAParentThatIsNotAnEpic(t *testing.T) {
	handler, _ := hierarchyUpdateHandler(t)
	refusal := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-epic", "base_event_id": "epic-event",
		"repo_addr": "30617:owner:repo", "parent": "task-child",
	}, 1, 10))
	if !strings.Contains(refusal, "not an epic") {
		t.Fatalf("refusal = %q, want the parent to be refused as a non-epic", refusal)
	}
}

// bd update --type and --acceptance were read by task/create and by nothing
// else, so both were signed and dropped on every update (nostrig-j1c).
func TestTaskUpdateAppliesClassificationAndAcceptanceCriteria(t *testing.T) {
	ledger := &memoryLedger{
		tasks: map[string]*beadspb.Issue{
			"task-1": {Id: "task-1", Title: "work", IssueType: "task", AcceptanceCriteria: "original"},
		},
		taskEventIDs: map[string]string{"task-1": "base-event"},
		queues:       map[string][]string{},
	}
	handler := testHandler(ledger)
	if body := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-1", "base_event_id": "base-event",
		"issue_type": "bug", "acceptance_criteria": "the corpus proves it",
	}, 1, 10)); body != "" {
		t.Fatalf("the update was refused: %s", body)
	}
	updated := ledger.tasks["task-1"]
	if updated.IssueType != "bug" || updated.AcceptanceCriteria != "the corpus proves it" {
		t.Fatalf("classification and acceptance criteria not applied: %#v", updated)
	}

	if body := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-1", "base_event_id": ledger.taskEventIDs["task-1"],
		"acceptance_criteria": "",
	}, 2, 20)); body != "" {
		t.Fatalf("the clearing update was refused: %s", body)
	}
	if cleared := ledger.tasks["task-1"]; cleared.AcceptanceCriteria != "" || cleared.IssueType != "bug" {
		t.Fatalf("an explicitly empty value must clear only what it names: %#v", cleared)
	}
}

// An explicitly empty bd --due clears the due date. The compatibility shell
// sends clear_fields, which is the one mechanism task/update clears a rich
// scalar through; the `clear_due_at` it used to send named nothing.
func TestTaskUpdateClearsTheDueDateThroughClearFields(t *testing.T) {
	ledger := &memoryLedger{
		tasks:        map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "work"}},
		taskEventIDs: map[string]string{"task-1": "base-event"},
		queues:       map[string][]string{},
	}
	handler := testHandler(ledger)
	if body := aliasResponseError(t, updateTask(t, handler, map[string]any{
		"task_id": "task-1", "base_event_id": "base-event", "clear_fields": []string{"due_at"},
	}, 1, 10)); body != "" {
		t.Fatalf("the clearing update was refused: %s", body)
	}
	if _, action := deltaScalar(ledger.lastProtocolDelta, protocol.TaskFieldDueAt); action != protocol.TaskScalarClear {
		t.Fatalf("due date scalar action = %q, want a clear: %#v", action, ledger.lastProtocolDelta)
	}
}

// Under dual-write the V2 document is read back from V3 alone, so a field that
// only one half carries is a mismatch that refuses the whole mutation. That is
// how nostrig-uh7's review-bearing create was found, and it is the risk every
// newly-wired update field runs: this proves all three survive the round trip
// with strict shadow equivalence enabled.
func TestTaskUpdateUnderDualWriteCarriesClassificationAcceptanceAndParent(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created",
	})
	fixture.commit(t, created)
	fixture.handler.Hierarchy = IndexStoreHierarchyCoordinator{Store: seededEpicIndex(t, fixture.repository)}

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	updated := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
		"issue_type":    "bug", "acceptance_criteria": "the coordinator reads it", "parent": "bd-epic1",
	})
	issue := updated.Bundle.ResultIssue
	if issue.IssueType != "bug" || issue.AcceptanceCriteria != "the coordinator reads it" || issue.Epic != "task-epic" {
		t.Fatalf("compatibility projection lost a field the update set: %#v", issue)
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(updated.Bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Task.IssueType != "bug" || checkpoint.Task.AcceptanceCriteria != "the coordinator reads it" || checkpoint.Task.ParentID != "task-epic" {
		t.Fatalf("V3 state lost a field the update set: %#v", checkpoint.Task)
	}
}

// An undeferral is only real if the coordinator accepts it, and the corpus
// mutation steps are dry runs: they build the request and never have it
// authorized, which is why bd sent no destination status for as long as it did
// (nostrig-cbm). This defers and then undefers a task for real, through the
// handler, the V3 materializer's lifecycle rules, and strict shadow
// equivalence, with exactly the parameters bd emits.
//
// `status: "open"` is bd's default destination and the RFC3339 `defer_until`
// is what bd renders; both are asserted against the renderer by
// TestUndeferNamesADestinationStatus and TestDeferRequiresRFC3339
// (`internal/bdcompat`), which this package cannot import because the
// compatibility shell is built on top of it.
func TestUndeferIsAcceptedWithTheDestinationBDSends(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created",
	})
	fixture.commit(t, created)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	deferred := fixture.prepare(t, "task/defer", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
		// The RFC3339 string bd renders, not the Unix seconds it used to send:
		// the coordinator's date parameters are strings and it converts them.
		"defer_until": fixture.now.Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if deferred.Bundle.ResultIssue.Status != beadspb.Status_STATUS_DEFERRED {
		t.Fatalf("defer did not project a deferred task: %#v", deferred.Bundle.ResultIssue)
	}
	fixture.commit(t, deferred)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	undeferred := fixture.prepare(t, "task/undefer", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1",
		"base_event_id": deferred.Bundle.CompatibilityEvent.ID.Hex(),
		"status":        "open",
	})
	if undeferred.Bundle.ResultIssue.Status != beadspb.Status_STATUS_OPEN {
		t.Fatalf("undefer did not project an open task: %#v", undeferred.Bundle.ResultIssue)
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(undeferred.Bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Task.Status != "open" || checkpoint.Task.DeferUntil != nil {
		t.Fatalf("V3 state is still deferred: status=%q defer_until=%v", checkpoint.Task.Status, checkpoint.Task.DeferUntil)
	}
}

// A due date is the same contract: bd sends the RFC3339 string the coordinator
// parses, and the V3 register holds the Unix seconds it converts to. Sending
// the seconds directly was refused, so no bd task ever carried a due date.
func TestDueDateIsAcceptedInTheFormBDSends(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	due := fixture.now.Add(48 * time.Hour).UTC().Truncate(time.Second)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created",
		"due_at": due.Format(time.RFC3339),
	})
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(created.Bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Task.DueAt == nil || *checkpoint.Task.DueAt != due.Unix() {
		t.Fatalf("V3 state carries no due date: %v", checkpoint.Task.DueAt)
	}
	fixture.commit(t, created)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	cleared := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
		"clear_fields":  []string{"due_at"},
	})
	// A fresh value, because decoding into the first would leave a field the
	// cleared state no longer carries exactly as it was.
	var afterClear protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(cleared.Bundle.CheckpointEvent.Content), &afterClear); err != nil {
		t.Fatal(err)
	}
	if afterClear.Task.DueAt != nil {
		t.Fatalf("an explicitly emptied --due left the date in place: %v", *afterClear.Task.DueAt)
	}
}

// The destination is checked by the materializer too, so a terminal one is
// refused by the coordinator even if a client found a way to send it. bd
// refuses it before signing; this is the authority behind that refusal.
func TestUndeferRefusesATerminalDestination(t *testing.T) {
	ledger := &memoryLedger{
		tasks:        map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "work", Status: beadspb.Status_STATUS_DEFERRED}},
		taskEventIDs: map[string]string{"task-1": "base-event"},
		queues:       map[string][]string{},
	}
	handler := testHandler(ledger)
	intent, err := nip34.BuildContextVMCommand("task/undefer", "server", map[string]any{
		"task_id": "task-1", "base_event_id": "base-event", "status": "closed",
	}, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	intent.ID, intent.PubKey = testID(7), testPubKey(1)
	response, err := handler.HandleIntent(context.Background(), intent, time.Unix(11, 0))
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if refusal := aliasResponseError(t, response); refusal == "" {
		t.Fatal("a terminal undefer destination was accepted")
	}
	if ledger.tasks["task-1"].Status != beadspb.Status_STATUS_DEFERRED {
		t.Fatal("the refused undeferral still changed the task")
	}
}

// seededEpicIndex is one active generation holding a single epic, which is the
// authoritative state a parent change is validated against.
func seededEpicIndex(t *testing.T, repository string) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/hierarchy.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	epic := protocol.TaskStateV3{
		ID: "task-epic", Repository: repository, IssueType: "epic",
		Aliases:  []string{"bd-epic1"},
		Metadata: map[string]string{protocol.DisplayAliasMetadataKey: "bd-epic1"},
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		generation := indexstore.GenerationRecord{
			Repository: repository, GenerationID: "generation", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation")),
		}
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, hierarchyCoordinatorRecord(t, "generation", epic), 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// servedBy records which repository a compatibility projection belongs to,
// which is how the coordinator resolves a task mutation's repository.
func servedBy(repository string) *beadspb.Metadata {
	return &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}}
}

// deltaScalar returns the value and action one rich scalar carries in a delta.
func deltaScalar(delta *TaskProtocolDelta, field protocol.TaskMutationField) (string, protocol.TaskScalarMutationAction) {
	if delta == nil {
		return "", ""
	}
	for _, scalar := range delta.Scalars {
		if scalar.Field == field {
			return string(json.RawMessage(scalar.Value)), scalar.Action
		}
	}
	return "", ""
}
