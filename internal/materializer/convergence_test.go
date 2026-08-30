package materializer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type convergenceView struct {
	snapshot  []byte
	conflicts []byte
	streams   []byte
	comments  []byte
	histories []byte
	pending   []byte
	frontier  []string
	state     StateInfo
}

type convergenceStream struct {
	Kind    StreamKind    `json:"kind"`
	Entries []AppendEntry `json:"entries,omitempty"`
}

type convergenceCommentHistory struct {
	CommentID string            `json:"comment_id"`
	Revisions []CommentRevision `json:"revisions"`
}

var convergenceStreams = []StreamKind{
	StreamCheckpoint, StreamComment, StreamNote, StreamLifecycle, StreamClaim,
	StreamReview, StreamEvidence, StreamExecution, StreamDelete, StreamGate,
}

func convergenceAuthorization(t *testing.T, event *gonostr.Event) AuthorizationDecision {
	t.Helper()
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil {
		t.Fatalf("fixture operation is invalid: %v", err)
	}
	switch operation.Op {
	case protocol.OpLifecycleTransition:
		decision := allowCapabilities(CapabilityMutation, CapabilityProtectedTransition)
		decision.ProtectedTransition = true
		return decision
	case protocol.OpClaimGrant:
		return allowCapabilities(CapabilityCoordination, CapabilityMutation)
	case protocol.OpReviewApprove, protocol.OpReviewReject:
		return allowCapabilities(CapabilityMutation, CapabilityReview)
	case protocol.OpGateRespond:
		return allowCapabilities(CapabilityGate, CapabilityMutation)
	case protocol.OpDeletePurgeMarker:
		return allowCapabilities(CapabilityCoordination, CapabilityMutation, CapabilityPurge)
	default:
		return allowMutation()
	}
}

func replayView(t *testing.T, events []*gonostr.Event, duplicateEvery int) convergenceView {
	t.Helper()
	m := newTestMaterializer(t)
	for i, event := range events {
		result := m.Apply(event, convergenceAuthorization(t, event))
		if result.Status == StatusRejected {
			t.Fatalf("valid fixture event %s rejected: %#v", event.ID.Hex(), result.Rejection)
		}
		if duplicateEvery > 0 && i%duplicateEvery == 0 {
			duplicate := m.Apply(event, convergenceAuthorization(t, event))
			if duplicate.Status == StatusRejected || !duplicate.Duplicate {
				t.Fatalf("duplicate delivery was not idempotent: %#v", duplicate)
			}
		}
	}
	if info := m.StateInfo(); info.PendingCount != 0 || info.RejectedCount != 0 {
		t.Fatalf("fixture did not completely apply: %#v pending=%#v", info, m.Pending())
	}
	snapshot, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	streamView := make([]convergenceStream, 0, len(convergenceStreams))
	for _, stream := range convergenceStreams {
		streamView = append(streamView, convergenceStream{Kind: stream, Entries: m.AppendEntries(stream)})
	}
	comments, histories := convergenceComments(t, m)
	return convergenceView{
		snapshot: mustMarshal(t, snapshot), conflicts: mustMarshal(t, m.Conflicts()),
		streams: mustMarshal(t, streamView), comments: comments, histories: histories,
		pending: mustMarshal(t, m.Pending()), frontier: m.Frontier(), state: m.StateInfo(),
	}
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func requireEquivalentView(t *testing.T, want, got convergenceView, context string) {
	t.Helper()
	if !bytes.Equal(want.snapshot, got.snapshot) || !bytes.Equal(want.conflicts, got.conflicts) ||
		!bytes.Equal(want.streams, got.streams) || !bytes.Equal(want.comments, got.comments) ||
		!bytes.Equal(want.histories, got.histories) || !bytes.Equal(want.pending, got.pending) ||
		!reflect.DeepEqual(want.frontier, got.frontier) || want.state != got.state {
		t.Fatalf("materialization diverged (%s)\nsnapshot=%s\nwant=%s\nconflicts=%s\nwant=%s\nstreams=%s\nwant=%s\ncomments=%s\nwant=%s\nhistories=%s\nwant=%s\npending=%s\nwant=%s\nfrontier=%v want=%v\nstate=%#v want=%#v",
			context, got.snapshot, want.snapshot, got.conflicts, want.conflicts,
			got.streams, want.streams, got.comments, want.comments, got.histories, want.histories,
			got.pending, want.pending, got.frontier, want.frontier, got.state, want.state)
	}
}

func TestExhaustiveSmallDAGPermutationConvergence(t *testing.T) {
	t.Run("scalars-append-authority", func(t *testing.T) {
		title := scalarSetEvent(t, "x-title", 10, "title", `"task"`)
		lifecycle := payloadEvent(t, "x-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
		left := scalarSetEvent(t, "x-title-left", 30, "title", `"left"`, lifecycle.ID.Hex())
		right := scalarSetEvent(t, "x-title-right", 30, "title", `"right"`, lifecycle.ID.Hex())
		comment := payloadEvent(t, "x-comment", 31, protocol.DomainComment, protocol.OpCommentAppend,
			protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "append"}, lifecycle.ID.Hex())
		recoverUntil := int64(32)
		softDelete := payloadEvent(t, "x-delete", 25, protocol.DomainTask, protocol.OpDeleteSoft,
			DeleteSoftPayload{Reason: "retention", RecoverUntil: &recoverUntil}, lifecycle.ID.Hex())
		purge := payloadEvent(t, "x-purge", 32, protocol.DomainTask, protocol.OpDeletePurgeMarker,
			PurgeMarkerPayload{Reason: "retention"}, softDelete.ID.Hex())
		assertEveryPermutationConverges(t, []*gonostr.Event{title, lifecycle, left, right, comment, softDelete, purge})
	})

	t.Run("or-set-and-same-edge-conflict", func(t *testing.T) {
		title := scalarSetEvent(t, "s-title", 10, "title", `"task"`)
		lifecycle := payloadEvent(t, "s-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
		left := setAddEvent(t, "s-left", 30, "labels", "priority", `"left"`, lifecycle.ID.Hex())
		right := setAddEvent(t, "s-right", 30, "labels", "priority", `"right"`, lifecycle.ID.Hex())
		removeLeft := setRemoveEvent(t, "s-remove", 40, "labels", "priority", []string{left.ID.Hex()}, []string{left.ID.Hex()})
		edgeLeft := dependencyAddEvent(t, "s-edge-left", 30, protocol.DependencyEdge{
			ID: "edge", Source: testCoordinate(t).TaskID, Target: "task-left", Type: "blocks",
		}, lifecycle.ID.Hex())
		edgeRight := dependencyAddEvent(t, "s-edge-right", 30, protocol.DependencyEdge{
			ID: "edge", Source: testCoordinate(t).TaskID, Target: "task-right", Type: "blocks",
		}, lifecycle.ID.Hex())
		assertEveryPermutationConverges(t, []*gonostr.Event{title, lifecycle, left, right, removeLeft, edgeLeft, edgeRight})
	})

	t.Run("stable-edge-add-remove", func(t *testing.T) {
		title := scalarSetEvent(t, "d-title", 10, "title", `"task"`)
		lifecycle := payloadEvent(t, "d-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
		add := dependencyAddEvent(t, "d-add", 30, protocol.DependencyEdge{
			ID: "edge", Source: testCoordinate(t).TaskID, Target: "task-2", Type: "blocks",
		}, lifecycle.ID.Hex())
		remove := dependencyRemoveEvent(t, "d-remove", 40, "edge", add.ID.Hex())
		comment := payloadEvent(t, "d-comment", 30, protocol.DomainComment, protocol.OpCommentAppend,
			protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "parallel append"}, lifecycle.ID.Hex())
		assertEveryPermutationConverges(t, []*gonostr.Event{title, lifecycle, add, remove, comment})
	})
}

func assertEveryPermutationConverges(t *testing.T, events []*gonostr.Event) {
	t.Helper()
	var baseline convergenceView
	count := 0
	forEachPermutation(events, func(permutation []*gonostr.Event) {
		view := replayView(t, permutation, 0)
		if count == 0 {
			baseline = view
		} else {
			requireEquivalentView(t, baseline, view, fmt.Sprintf("permutation %d", count))
		}
		count++
	})
	if count == 0 {
		t.Fatal("permutation corpus was empty")
	}
}

func TestRandomizedMixedDAGPermutationConvergence(t *testing.T) {
	const seed int64 = 0x4d544350
	rng := rand.New(rand.NewSource(seed))
	events := randomizedDAG(t, rand.New(rand.NewSource(seed)), 24)
	baseline := replayView(t, events, 0)
	for trial := 0; trial < 40; trial++ {
		permutation := append([]*gonostr.Event(nil), events...)
		rng.Shuffle(len(permutation), func(i, j int) { permutation[i], permutation[j] = permutation[j], permutation[i] })
		view := replayView(t, permutation, 3)
		requireEquivalentView(t, baseline, view, fmt.Sprintf("seed=%d trial=%d", seed, trial))
	}
}

func randomizedDAG(t *testing.T, rng *rand.Rand, count int) []*gonostr.Event {
	t.Helper()
	title := scalarSetEvent(t, "r-title", 10, "title", `"randomized"`)
	lifecycle := payloadEvent(t, "r-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	events := []*gonostr.Event{title, lifecycle}
	for i := 0; i < count; i++ {
		parents := randomParents(rng, events, 2)
		name := fmt.Sprintf("r-%02d-%d", i, rng.Int63())
		createdAt := int64(30 + i/3)
		switch i % 4 {
		case 0:
			fields := []string{"description", "owner", "notes"}
			value, _ := json.Marshal(fmt.Sprintf("value-%d-%d", i, rng.Intn(5)))
			events = append(events, scalarSetEvent(t, name, createdAt, fields[rng.Intn(len(fields))], string(value), parents...))
		case 1:
			field := []string{"labels", "skills"}[rng.Intn(2)]
			element := fmt.Sprintf("element-%d", rng.Intn(4))
			value, _ := json.Marshal(fmt.Sprintf("set-value-%d", rng.Intn(6)))
			events = append(events, setAddEvent(t, name, createdAt, field, element, string(value), parents...))
		case 2:
			edgeID := fmt.Sprintf("edge-%d", rng.Intn(4))
			edge := protocol.DependencyEdge{ID: edgeID, Source: testCoordinate(t).TaskID,
				Target: fmt.Sprintf("task-%d", rng.Intn(8)), Type: "blocks"}
			events = append(events, dependencyAddEvent(t, name, createdAt, edge, parents...))
		case 3:
			events = append(events, payloadEvent(t, name, createdAt, protocol.DomainComment, protocol.OpCommentAppend,
				protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: fmt.Sprintf("comment-%d", i)}, parents...))
		}
	}
	return events
}

func randomParents(rng *rand.Rand, events []*gonostr.Event, maximum int) []string {
	count := rng.Intn(maximum + 1)
	if count > len(events) {
		count = len(events)
	}
	indices := rng.Perm(len(events))[:count]
	parents := make([]string, 0, count)
	for _, index := range indices {
		parents = append(parents, events[index].ID.Hex())
	}
	sort.Strings(parents)
	return parents
}

func TestPartitionMergeConvergence(t *testing.T) {
	title := scalarSetEvent(t, "p-title", 10, "title", `"partitioned"`)
	lifecycle := payloadEvent(t, "p-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	description := scalarSetEvent(t, "p-description", 30, "description", `"partition-a"`, lifecycle.ID.Hex())
	label := setAddEvent(t, "p-label", 40, "labels", "a", `"partition-a"`, description.ID.Hex())
	edge := dependencyAddEvent(t, "p-edge", 30, protocol.DependencyEdge{
		ID: "partition-edge", Source: testCoordinate(t).TaskID, Target: "task-b", Type: "blocks",
	}, lifecycle.ID.Hex())
	comment := payloadEvent(t, "p-comment", 40, protocol.DomainComment, protocol.OpCommentAppend,
		protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "partition-b"}, edge.ID.Hex())
	join := dependencyRemoveEvent(t, "p-join", 50, "partition-edge", label.ID.Hex(), comment.ID.Hex())

	partitionA := []*gonostr.Event{description, label}
	partitionB := []*gonostr.Event{edge, comment}
	leftOrder := append([]*gonostr.Event{title, lifecycle}, partitionA...)
	leftOrder = append(leftOrder, partitionB...)
	leftOrder = append(leftOrder, join)
	rightOrder := append([]*gonostr.Event{title, lifecycle}, partitionB...)
	rightOrder = append(rightOrder, partitionA...)
	rightOrder = append(rightOrder, join)
	requireEquivalentView(t, replayView(t, leftOrder, 2), replayView(t, rightOrder, 2), "partition A/B merge order")
}

func TestPermanentMissingParentAndLateRepair(t *testing.T) {
	title := scalarSetEvent(t, "m-title", 10, "title", `"missing"`)
	lifecycle := payloadEvent(t, "m-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	missing := scalarSetEvent(t, "m-missing", 30, "description", `"arrived"`, lifecycle.ID.Hex())
	child := scalarSetEvent(t, "m-child", 40, "owner", `"owner"`, missing.ID.Hex())
	descendant := scalarSetEvent(t, "m-descendant", 50, "notes", `"descendant"`, child.ID.Hex())

	orders := [][]*gonostr.Event{{title, lifecycle, child, descendant}, {descendant, child, lifecycle, title}}
	var baseline convergenceView
	var pendingEngine *TaskMaterializer
	for index, order := range orders {
		m := newTestMaterializer(t)
		for _, event := range order {
			result := m.Apply(event, convergenceAuthorization(t, event))
			if result.Status == StatusRejected {
				t.Fatalf("pending fixture rejected: %#v", result.Rejection)
			}
		}
		view := viewOfMaterializer(t, m)
		if index == 0 {
			baseline, pendingEngine = view, m
		} else {
			requireEquivalentView(t, baseline, view, "permanently missing parent")
		}
	}
	if baseline.state.Completeness != CompletenessPendingParents || baseline.state.PendingCount != 2 {
		t.Fatalf("missing-parent state = %#v", baseline.state)
	}
	result := pendingEngine.Apply(missing, convergenceAuthorization(t, missing))
	if result.Status != StatusApplied || len(result.Cascade) != 2 {
		t.Fatalf("late parent did not release descendants: %#v", result)
	}
	repaired := viewOfMaterializer(t, pendingEngine)
	uninterrupted := replayView(t, []*gonostr.Event{title, lifecycle, missing, child, descendant}, 0)
	requireEquivalentView(t, uninterrupted, repaired, "late missing-parent repair")
}

func TestTerminalParentRejectionConverges(t *testing.T) {
	title := scalarSetEvent(t, "j-title", 10, "title", `"rejection"`)
	lifecycle := payloadEvent(t, "j-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	invalidParent := scalarSetEvent(t, "j-invalid", 30, "unknown_field", `"nope"`, lifecycle.ID.Hex())
	descendant := scalarSetEvent(t, "j-descendant", 40, "description", `"must not apply"`, invalidParent.ID.Hex())
	orders := [][]*gonostr.Event{{title, lifecycle, descendant, invalidParent}, {invalidParent, descendant, lifecycle, title}}
	views := make([]convergenceView, 0, len(orders))
	for _, order := range orders {
		m := newTestMaterializer(t)
		for _, event := range order {
			m.Apply(event, convergenceAuthorization(t, event))
		}
		views = append(views, viewOfMaterializer(t, m))
	}
	requireEquivalentView(t, views[0], views[1], "terminal parent rejection")
	if views[0].state.RejectedCount != 2 || views[0].state.PendingCount != 0 {
		t.Fatalf("terminal rejection state = %#v", views[0].state)
	}
}

func viewOfMaterializer(t *testing.T, m *TaskMaterializer) convergenceView {
	t.Helper()
	snapshot, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	streams := make([]convergenceStream, 0, len(convergenceStreams))
	for _, stream := range convergenceStreams {
		streams = append(streams, convergenceStream{Kind: stream, Entries: m.AppendEntries(stream)})
	}
	comments, histories := convergenceComments(t, m)
	return convergenceView{
		snapshot: mustMarshal(t, snapshot), conflicts: mustMarshal(t, m.Conflicts()),
		streams: mustMarshal(t, streams), comments: comments, histories: histories,
		pending: mustMarshal(t, m.Pending()), frontier: m.Frontier(), state: m.StateInfo(),
	}
}

func convergenceComments(t *testing.T, m *TaskMaterializer) ([]byte, []byte) {
	t.Helper()
	comments := m.Comments()
	histories := make([]convergenceCommentHistory, 0, len(comments))
	for _, comment := range comments {
		histories = append(histories, convergenceCommentHistory{CommentID: comment.ID, Revisions: m.CommentHistory(comment.ID)})
	}
	return mustMarshal(t, comments), mustMarshal(t, histories)
}

func TestCheckpointBootstrapPropertyAgainstFullHistory(t *testing.T) {
	const seed int64 = 0x62736973
	for trial := 0; trial < 12; trial++ {
		full, _, _ := publishableHistory(t)
		checkpoint, err := full.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		basis, err := full.ExportReplayBasis()
		if err != nil {
			t.Fatal(err)
		}
		restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &basis, allowMutation())
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewSource(seed + int64(trial)))
		later := randomizedLaterOperations(t, rng, checkpoint.Frontier, trial)
		rng.Shuffle(len(later), func(i, j int) { later[i], later[j] = later[j], later[i] })
		for _, event := range later {
			fullResult := full.Apply(event, convergenceAuthorization(t, event))
			restoredResult := restored.Apply(event, convergenceAuthorization(t, event))
			if fullResult.Status != restoredResult.Status {
				t.Fatalf("seed=%d trial=%d apply status mismatch: %#v / %#v", seed, trial, fullResult, restoredResult)
			}
		}
		requireEquivalentView(t, viewOfMaterializer(t, full), viewOfMaterializer(t, restored),
			fmt.Sprintf("checkpoint seed=%d trial=%d", seed, trial))
	}
}

func randomizedLaterOperations(t *testing.T, rng *rand.Rand, frontier []string, trial int) []*gonostr.Event {
	t.Helper()
	parents := append([]string(nil), frontier...)
	first := scalarSetEvent(t, fmt.Sprintf("b-%d-first", trial), 100, "description", `"after checkpoint"`, parents...)
	second := setAddEvent(t, fmt.Sprintf("b-%d-set", trial), 101, "skills", "go", `"go"`, first.ID.Hex())
	third := dependencyAddEvent(t, fmt.Sprintf("b-%d-edge", trial), 101, protocol.DependencyEdge{
		ID: "after-edge", Source: testCoordinate(t).TaskID, Target: fmt.Sprintf("task-%d", rng.Intn(10)), Type: "blocks",
	}, first.ID.Hex())
	fourth := payloadEvent(t, fmt.Sprintf("b-%d-comment", trial), 102, protocol.DomainComment, protocol.OpCommentAppend,
		protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "after"}, second.ID.Hex(), third.ID.Hex())
	fifth := scalarSetEvent(t, fmt.Sprintf("b-%d-owner", trial), 103, "owner", `"worker"`, fourth.ID.Hex())
	return []*gonostr.Event{first, second, third, fourth, fifth}
}
