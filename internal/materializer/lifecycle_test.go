package materializer

import (
	"bytes"
	"encoding/json"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func seedOpenLifecycle(t *testing.T, m *TaskMaterializer, prefix string) *gonostr.Event {
	t.Helper()
	title := scalarSetEvent(t, prefix+"-title", 1, "title", `"task"`)
	requireStatus(t, m.Apply(title, allowMutation()), StatusApplied)
	open := payloadEvent(t, prefix+"-open", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	requireStatus(t, m.Apply(open, allowMutation()), StatusApplied)
	return open
}

func protectedMutation() AuthorizationDecision {
	decision := allowCapabilities(CapabilityMutation, CapabilityProtectedTransition)
	decision.ProtectedTransition = true
	return decision
}

func purgeMutation() AuthorizationDecision {
	return allowCapabilities(CapabilityCoordination, CapabilityMutation, CapabilityPurge)
}

func TestArchivedAtScalarConvergesAndClears(t *testing.T) {
	m := newTestMaterializer(t)
	older := scalarSetEvent(t, "archive-scalar-older", 10, "archived_at", `10`)
	newer := scalarSetEvent(t, "archive-scalar-newer", 20, "archived_at", `20`)
	requireStatus(t, m.Apply(newer, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(older, allowMutation()), StatusApplied)
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.ArchivedAt == nil || *snapshot.Task.ArchivedAt != 20 {
		t.Fatalf("archived_at = %v, want 20", snapshot.Task.ArchivedAt)
	}
	conflicts := m.Conflicts()
	if len(conflicts) != 1 || conflicts[0].Field != "archived_at" || conflicts[0].Winner.EventID != newer.ID.Hex() {
		t.Fatalf("archive conflicts = %#v", conflicts)
	}
	clear := scalarClearEvent(t, "archive-scalar-clear", 30, "archived_at", older.ID.Hex(), newer.ID.Hex())
	requireStatus(t, m.Apply(clear, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.ArchivedAt != nil || len(m.Conflicts()) != 0 {
		t.Fatalf("archive clear task=%#v conflicts=%#v", snapshot.Task, m.Conflicts())
	}
}

func TestLifecycleActionlessPayloadRemainsTransition(t *testing.T) {
	m := newTestMaterializer(t)
	transition := payloadEvent(t, "actionless-transition", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "in_progress", StatusCategory: protocol.StatusStarted, Reason: "work"})
	requireStatus(t, m.Apply(transition, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Status != "in_progress" || snapshot.Task.StatusCategory != protocol.StatusStarted ||
		snapshot.Task.StartedAt == nil || *snapshot.Task.StartedAt != 10 {
		t.Fatalf("actionless task = %#v", snapshot.Task)
	}
}

func TestDeferUndeferReopenAndArchiveSemantics(t *testing.T) {
	m := newTestMaterializer(t)
	open := seedOpenLifecycle(t, m, "lifecycle-actions")

	for _, test := range []struct {
		name  string
		at    int64
		until int64
	}{
		{name: "past", at: 10, until: 9},
		{name: "equal", at: 10, until: 10},
	} {
		deferEvent := payloadEvent(t, "defer-"+test.name, test.at, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, DeferUntil: &test.until}, open.ID.Hex())
		requireCode(t, m.Apply(deferEvent, allowMutation()), CodeIllegalTransition)
	}

	deferUntil := int64(30)
	deferEvent := payloadEvent(t, "defer-future", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, DeferUntil: &deferUntil}, open.ID.Hex())
	requireStatus(t, m.Apply(deferEvent, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Status != "deferred" || snapshot.Task.DeferUntil == nil || *snapshot.Task.DeferUntil != deferUntil {
		t.Fatalf("deferred task = %#v", snapshot.Task)
	}

	missingDestination := payloadEvent(t, "undefer-missing", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionUndefer}, deferEvent.ID.Hex())
	requireCode(t, m.Apply(missingDestination, allowMutation()), CodeIllegalTransition)

	undefer := payloadEvent(t, "undefer-started", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionUndefer, Status: "in_progress", StatusCategory: protocol.StatusStarted}, deferEvent.ID.Hex())
	requireStatus(t, m.Apply(undefer, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Status != "in_progress" || snapshot.Task.DeferUntil != nil || snapshot.Task.StartedAt == nil || *snapshot.Task.StartedAt != 20 {
		t.Fatalf("undeferred task = %#v", snapshot.Task)
	}

	closed := payloadEvent(t, "lifecycle-close", 40, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "closed", StatusCategory: protocol.StatusCompleted, Reason: "done"}, undefer.ID.Hex())
	requireStatus(t, m.Apply(closed, allowMutation()), StatusApplied)
	reopen := payloadEvent(t, "lifecycle-reopen", 50, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionReopen, Status: "open", StatusCategory: protocol.StatusUnstarted}, closed.ID.Hex())
	requireCode(t, m.Apply(reopen, allowMutation()), CodeAuthorityMissing)
	reopen = payloadEvent(t, "lifecycle-reopen-allowed", 50, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionReopen, Status: "open", StatusCategory: protocol.StatusUnstarted}, closed.ID.Hex())
	requireStatus(t, m.Apply(reopen, protectedMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Status != "open" || snapshot.Task.ClosedAt != nil || snapshot.Task.CloseReason != "" || snapshot.Task.DeferUntil != nil {
		t.Fatalf("reopened task = %#v", snapshot.Task)
	}

	archive := payloadEvent(t, "lifecycle-archive", 60, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionArchive}, reopen.ID.Hex())
	requireCode(t, m.Apply(archive, allowMutation()), CodeAuthorityMissing)
	archive = payloadEvent(t, "lifecycle-archive-allowed", 60, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionArchive}, reopen.ID.Hex())
	requireStatus(t, m.Apply(archive, protectedMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.ArchivedAt == nil || *snapshot.Task.ArchivedAt != 60 || snapshot.Task.Status != "open" {
		t.Fatalf("archived task = %#v", snapshot.Task)
	}
	unarchive := payloadEvent(t, "lifecycle-unarchive", 70, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionUnarchive}, archive.ID.Hex())
	requireStatus(t, m.Apply(unarchive, protectedMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.ArchivedAt != nil || snapshot.Task.Status != "open" {
		t.Fatalf("unarchived task = %#v", snapshot.Task)
	}
}

func TestUndeferOpenAndReopenStartedDestinations(t *testing.T) {
	m := newTestMaterializer(t)
	open := seedOpenLifecycle(t, m, "destination-variants")
	deferUntil := int64(30)
	deferEvent := payloadEvent(t, "destination-defer", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, DeferUntil: &deferUntil}, open.ID.Hex())
	requireStatus(t, m.Apply(deferEvent, allowMutation()), StatusApplied)
	undefer := payloadEvent(t, "destination-undefer-open", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionUndefer, Status: "open", StatusCategory: protocol.StatusUnstarted}, deferEvent.ID.Hex())
	requireStatus(t, m.Apply(undefer, allowMutation()), StatusApplied)
	closed := payloadEvent(t, "destination-close", 30, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "closed", StatusCategory: protocol.StatusCompleted, Reason: "done"}, undefer.ID.Hex())
	requireStatus(t, m.Apply(closed, allowMutation()), StatusApplied)
	reopen := payloadEvent(t, "destination-reopen-started", 40, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionReopen, Status: "in_progress", StatusCategory: protocol.StatusStarted}, closed.ID.Hex())
	requireStatus(t, m.Apply(reopen, protectedMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Status != "in_progress" || snapshot.Task.ClosedAt != nil || snapshot.Task.CloseReason != "" ||
		snapshot.Task.StartedAt == nil || *snapshot.Task.StartedAt != 40 {
		t.Fatalf("reopened started task = %#v", snapshot.Task)
	}
}

func TestReservedLifecycleTerminalsAndLinkConflicts(t *testing.T) {
	t.Run("duplicate", func(t *testing.T) {
		m := newTestMaterializer(t)
		open := seedOpenLifecycle(t, m, "duplicate")
		duplicate := payloadEvent(t, "duplicate-merge", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionDuplicateMerge, Status: "duplicate", StatusCategory: protocol.StatusCanceled, RelatedTaskID: "task-2", Reason: "same"}, open.ID.Hex())
		requireCode(t, m.Apply(duplicate, allowMutation()), CodeAuthorityMissing)
		duplicate = payloadEvent(t, "duplicate-merge-allowed", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionDuplicateMerge, Status: "duplicate", StatusCategory: protocol.StatusCanceled, RelatedTaskID: "task-2", Reason: "same"}, open.ID.Hex())
		requireStatus(t, m.Apply(duplicate, protectedMutation()), StatusApplied)
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.DuplicateOf != "task-2" || snapshot.Task.Status != "duplicate" || snapshot.Task.ClosedAt == nil || *snapshot.Task.ClosedAt != 10 {
			t.Fatalf("duplicate task = %#v", snapshot.Task)
		}
		reopen := payloadEvent(t, "duplicate-reopen", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionReopen, Status: "open", StatusCategory: protocol.StatusUnstarted}, duplicate.ID.Hex())
		requireCode(t, m.Apply(reopen, protectedMutation()), CodeIllegalTransition)
	})

	t.Run("supersede", func(t *testing.T) {
		m := newTestMaterializer(t)
		open := seedOpenLifecycle(t, m, "supersede")
		supersede := payloadEvent(t, "supersede-transition", 10, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionSupersede, Status: "superseded", StatusCategory: protocol.StatusCanceled, RelatedTaskID: "task-new", Reason: "replacement"}, open.ID.Hex())
		requireStatus(t, m.Apply(supersede, protectedMutation()), StatusApplied)
		snapshot, _ := snapshotForReducerTest(m)
		if snapshot.Task.SupersededBy != "task-new" || snapshot.Task.Status != "superseded" || snapshot.Task.CloseReason != "replacement" {
			t.Fatalf("superseded task = %#v", snapshot.Task)
		}
		relink := payloadEvent(t, "supersede-relink", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Action: LifecycleActionSupersede, Status: "superseded", StatusCategory: protocol.StatusCanceled, RelatedTaskID: "task-other"}, supersede.ID.Hex())
		requireCode(t, m.Apply(relink, protectedMutation()), CodeIllegalTransition)
	})
}

func TestRestoreAndPurgeRecoveryBoundaries(t *testing.T) {
	for _, test := range []struct {
		name      string
		at        int64
		wantApply bool
	}{
		{name: "before", at: 19, wantApply: true},
		{name: "equal", at: 20, wantApply: false},
		{name: "after", at: 21, wantApply: false},
	} {
		t.Run("restore-"+test.name, func(t *testing.T) {
			m := newTestMaterializer(t)
			recoverUntil := int64(20)
			soft := payloadEvent(t, "restore-soft-"+test.name, 10, protocol.DomainTask, protocol.OpDeleteSoft,
				DeleteSoftPayload{RecoverUntil: &recoverUntil})
			requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
			restore := payloadEvent(t, "restore-boundary-"+test.name, test.at, protocol.DomainTask, protocol.OpDeleteRestore,
				DeleteRestorePayload{Reason: "needed"}, soft.ID.Hex())
			result := m.Apply(restore, allowMutation())
			if test.wantApply {
				requireStatus(t, result, StatusApplied)
				snapshot, _ := snapshotForReducerTest(m)
				if snapshot.Task.DeletedAt != nil || snapshot.Task.RecoverUntil != nil {
					t.Fatalf("restored task = %#v", snapshot.Task)
				}
			} else {
				requireCode(t, result, CodeIllegalTransition)
			}
		})
	}

	for _, test := range []struct {
		name      string
		at        int64
		wantApply bool
	}{
		{name: "before", at: 19, wantApply: false},
		{name: "equal", at: 20, wantApply: true},
		{name: "after", at: 21, wantApply: true},
	} {
		t.Run("purge-"+test.name, func(t *testing.T) {
			m := newTestMaterializer(t)
			recoverUntil := int64(20)
			soft := payloadEvent(t, "purge-soft-"+test.name, 10, protocol.DomainTask, protocol.OpDeleteSoft,
				DeleteSoftPayload{RecoverUntil: &recoverUntil})
			requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
			purge := payloadEvent(t, "purge-boundary-"+test.name, test.at, protocol.DomainTask, protocol.OpDeletePurgeMarker,
				PurgeMarkerPayload{Reason: "expired"}, soft.ID.Hex())
			result := m.Apply(purge, purgeMutation())
			if test.wantApply {
				requireStatus(t, result, StatusApplied)
				snapshot, _ := snapshotForReducerTest(m)
				if snapshot.Task.Status != purgedStatus || snapshot.Task.ClosedAt == nil || *snapshot.Task.ClosedAt != test.at {
					t.Fatalf("purged task = %#v", snapshot.Task)
				}
			} else {
				requireCode(t, result, CodeIllegalTransition)
			}
		})
	}
}

func TestRestoreWithoutDeadlineRemainsAvailableAndPurgeRequiresDeadline(t *testing.T) {
	m := newTestMaterializer(t)
	soft := payloadEvent(t, "no-deadline-soft", 10, protocol.DomainTask, protocol.OpDeleteSoft, DeleteSoftPayload{})
	requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
	purge := payloadEvent(t, "no-deadline-purge", 100, protocol.DomainTask, protocol.OpDeletePurgeMarker,
		PurgeMarkerPayload{Reason: "retention"}, soft.ID.Hex())
	requireCode(t, m.Apply(purge, purgeMutation()), CodeIllegalTransition)
	restore := payloadEvent(t, "no-deadline-restore", 1_000_000, protocol.DomainTask, protocol.OpDeleteRestore,
		DeleteRestorePayload{Reason: "still recoverable"}, soft.ID.Hex())
	requireStatus(t, m.Apply(restore, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.DeletedAt != nil || snapshot.Task.RecoverUntil != nil {
		t.Fatalf("no-deadline restore task = %#v", snapshot.Task)
	}
}

func TestDeletedAndPurgedTasksRejectCausalMutations(t *testing.T) {
	m := newTestMaterializer(t)
	recoverUntil := int64(20)
	soft := payloadEvent(t, "guard-soft", 10, protocol.DomainTask, protocol.OpDeleteSoft,
		DeleteSoftPayload{RecoverUntil: &recoverUntil})
	requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
	causalMutation := scalarSetEvent(t, "guard-causal", 11, "description", `"blocked"`, soft.ID.Hex())
	requireCode(t, m.Apply(causalMutation, allowMutation()), CodeIllegalTransition)
	concurrentMutation := scalarSetEvent(t, "guard-concurrent", 11, "description", `"allowed"`)
	requireStatus(t, m.Apply(concurrentMutation, allowMutation()), StatusApplied)
	purge := payloadEvent(t, "guard-purge", 20, protocol.DomainTask, protocol.OpDeletePurgeMarker,
		PurgeMarkerPayload{Reason: "expired"}, soft.ID.Hex())
	requireStatus(t, m.Apply(purge, purgeMutation()), StatusApplied)
	afterPurge := scalarSetEvent(t, "guard-after-purge", 21, "description", `"blocked"`, purge.ID.Hex())
	requireCode(t, m.Apply(afterPurge, allowMutation()), CodeIllegalTransition)
}

func TestPurgeCheckpointRedactsContentButRetainsAuditConflicts(t *testing.T) {
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "redact-title", 1, "title", `"secret title"`)
	open := payloadEvent(t, "redact-open", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	descriptionLeft := scalarSetEvent(t, "redact-description-left", 3, "description", `"left secret"`, open.ID.Hex())
	descriptionRight := scalarSetEvent(t, "redact-description-right", 4, "description", `"right secret"`, open.ID.Hex())
	metadata := scalarSetEvent(t, "redact-metadata", 5, "metadata/token", `"metadata secret"`, open.ID.Hex())
	skill := setAddEvent(t, "redact-skill", 6, "skills", "skill-secret", `"skill secret"`, open.ID.Hex())
	edge := dependencyAddEvent(t, "redact-edge", 7, protocol.DependencyEdge{
		ID: "secret-edge", Source: testCoordinate(t).TaskID, Target: "secret-target", Type: "blocks",
	}, open.ID.Hex())
	evidence := payloadEvent(t, "redact-evidence", 8, protocol.DomainTask, protocol.OpEvidenceAttach,
		EvidenceAttachPayload(protocol.TaskArtifact{URL: "https://blossom.example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}), open.ID.Hex())
	for _, event := range []*gonostr.Event{title, open, descriptionLeft, descriptionRight, metadata, skill, edge, evidence} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	recoverUntil := int64(20)
	soft := payloadEvent(t, "redact-soft", 10, protocol.DomainTask, protocol.OpDeleteSoft,
		DeleteSoftPayload{Reason: "retention", RecoverUntil: &recoverUntil},
		descriptionLeft.ID.Hex(), descriptionRight.ID.Hex(), metadata.ID.Hex(), skill.ID.Hex(), edge.ID.Hex(), evidence.ID.Hex())
	requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
	purge := payloadEvent(t, "redact-purge", 20, protocol.DomainTask, protocol.OpDeletePurgeMarker,
		PurgeMarkerPayload{Reason: "expired"}, soft.ID.Hex())
	requireStatus(t, m.Apply(purge, purgeMutation()), StatusApplied)

	if len(m.Conflicts()) == 0 {
		t.Fatal("purge erased internal audit conflicts")
	}
	checkpoint, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Conflicts) != 0 {
		t.Fatalf("purged checkpoint conflicts = %#v", checkpoint.Conflicts)
	}
	if checkpoint.Task.Title != "[purged]" || checkpoint.Task.Status != purgedStatus || checkpoint.Task.StatusCategory != protocol.StatusCanceled ||
		checkpoint.Task.DeletedAt == nil || checkpoint.Task.RecoverUntil == nil || checkpoint.Task.ClosedAt == nil {
		t.Fatalf("purged checkpoint task = %#v", checkpoint.Task)
	}
	if checkpoint.Task.Description != "" || checkpoint.Task.Metadata != nil || checkpoint.Task.Skills != nil ||
		checkpoint.Task.Dependencies != nil || checkpoint.Task.DuplicateOf != "" || checkpoint.Task.Pinned {
		t.Fatalf("purged checkpoint leaked rich content: %#v", checkpoint.Task)
	}
	raw, _ := json.Marshal(checkpoint)
	for _, secret := range []string{"secret title", "left secret", "right secret", "metadata secret", "skill secret", "secret-target"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("purged checkpoint leaked %q: %s", secret, raw)
		}
	}
	second, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	secondRaw, _ := json.Marshal(second)
	if !bytes.Equal(raw, secondRaw) {
		t.Fatalf("repeated purged snapshot changed\nfirst=%s\nsecond=%s", raw, secondRaw)
	}
	firstConflicts, _ := json.Marshal(m.Conflicts())
	secondConflicts, _ := json.Marshal(m.Conflicts())
	if !bytes.Equal(firstConflicts, secondConflicts) {
		t.Fatalf("repeated audit conflicts changed: %s != %s", firstConflicts, secondConflicts)
	}
}

func TestLifecycleDAGConvergesAcrossEveryPermutation(t *testing.T) {
	title := scalarSetEvent(t, "lifecycle-perm-title", 1, "title", `"task"`)
	open := payloadEvent(t, "lifecycle-perm-open", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	deferUntil := int64(20)
	deferEvent := payloadEvent(t, "lifecycle-perm-defer", 3, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, DeferUntil: &deferUntil}, open.ID.Hex())
	undefer := payloadEvent(t, "lifecycle-perm-undefer", 4, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionUndefer, Status: "in_progress", StatusCategory: protocol.StatusStarted}, deferEvent.ID.Hex())
	archive := payloadEvent(t, "lifecycle-perm-archive", 5, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Action: LifecycleActionArchive}, undefer.ID.Hex())
	events := []*gonostr.Event{title, open, deferEvent, undefer, archive}

	var baselineSnapshot, baselineConflicts []byte
	count := 0
	forEachPermutation(events, func(permutation []*gonostr.Event) {
		m := newTestMaterializer(t)
		for _, event := range permutation {
			result := m.Apply(event, protectedMutation())
			if result.Status != StatusApplied && result.Status != StatusPendingParent {
				t.Fatalf("lifecycle permutation rejected %s: %#v", event.ID.Hex(), result.Rejection)
			}
		}
		if info := m.StateInfo(); info.PendingCount != 0 || info.AppliedCount != len(events) {
			t.Fatalf("incomplete lifecycle permutation: %#v", info)
		}
		snapshot, err := m.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		snapshotJSON, _ := json.Marshal(snapshot)
		conflictsJSON, _ := json.Marshal(m.Conflicts())
		if count == 0 {
			baselineSnapshot, baselineConflicts = snapshotJSON, conflictsJSON
		} else if !bytes.Equal(snapshotJSON, baselineSnapshot) || !bytes.Equal(conflictsJSON, baselineConflicts) {
			t.Fatalf("lifecycle permutation diverged\nsnapshot=%s\nwant=%s\nconflicts=%s\nwant=%s",
				snapshotJSON, baselineSnapshot, conflictsJSON, baselineConflicts)
		}
		count++
	})
	if count != 120 {
		t.Fatalf("permutations = %d, want 120", count)
	}
}

func TestPurgedTaskPreservesArtifactReferencesAndPurgedAt(t *testing.T) {
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "preserve-title", 1, "title", `"task"`)
	open := payloadEvent(t, "preserve-open", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	evidence := payloadEvent(t, "preserve-evidence", 8, protocol.DomainTask, protocol.OpEvidenceAttach,
		EvidenceAttachPayload(protocol.TaskArtifact{URL: "https://blossom.example.com/eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", SHA256: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}), open.ID.Hex())
	for _, event := range []*gonostr.Event{title, open, evidence} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	recoverUntil := int64(20)
	soft := payloadEvent(t, "preserve-soft", 10, protocol.DomainTask, protocol.OpDeleteSoft,
		DeleteSoftPayload{Reason: "retention", RecoverUntil: &recoverUntil}, evidence.ID.Hex())
	requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
	purge := payloadEvent(t, "preserve-purge", 20, protocol.DomainTask, protocol.OpDeletePurgeMarker,
		PurgeMarkerPayload{Reason: "expired"}, soft.ID.Hex())
	requireStatus(t, m.Apply(purge, purgeMutation()), StatusApplied)

	checkpoint, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Task.Title != "[purged]" || checkpoint.Task.Status != purgedStatus || checkpoint.Task.StatusCategory != protocol.StatusCanceled {
		t.Fatalf("existing purge behaviour altered: %#v", checkpoint.Task)
	}
	if checkpoint.Task.ClosedAt == nil || *checkpoint.Task.ClosedAt != 20 {
		t.Fatalf("purged closed_at = %v, want 20", checkpoint.Task.ClosedAt)
	}
	if checkpoint.Task.PurgedAt == nil || *checkpoint.Task.PurgedAt != 20 {
		t.Fatalf("purged_at = %v, want 20", checkpoint.Task.PurgedAt)
	}
	if checkpoint.Task.DeletedAt == nil || checkpoint.Task.RecoverUntil == nil {
		t.Fatalf("purged task lost delete metadata: %#v", checkpoint.Task)
	}
	if len(checkpoint.Task.Evidence) != 1 {
		t.Fatalf("evidence = %d items, want 1 preserved", len(checkpoint.Task.Evidence))
	}
}

func TestImportedLifecycleAssertionsPreserveLegacyChronology(t *testing.T) {
	started, blocked := int64(10), int64(20)
	payload := LifecycleTransitionPayload{
		Status: "blocked", StatusCategory: protocol.StatusStarted,
		AssertedStartedAt: &started, AssertedBlockedAt: &blocked,
	}
	ordinary := payloadEvent(t, "asserted-lifecycle-ordinary", 100, protocol.DomainTask, protocol.OpLifecycleTransition, payload)
	requireCode(t, newTestMaterializer(t).Apply(ordinary, allowMutation()), CodeInvalidValue)

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	imported := testEvent(t, "asserted-lifecycle-imported", 100, protocol.Operation{
		Domain: protocol.DomainTask, Op: protocol.OpLifecycleTransition, Value: raw,
		Import: &protocol.ImportMetadata{BatchID: "legacy-batch", Source: "kind-30900", SourceID: "legacy-revision"},
	})
	m := newTestMaterializer(t)
	requireStatus(t, m.Apply(imported, allowMutation()), StatusApplied)
	snapshot, err := snapshotForReducerTest(m)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Task.StartedAt == nil || *snapshot.Task.StartedAt != started || snapshot.Task.BlockedAt == nil || *snapshot.Task.BlockedAt != blocked {
		t.Fatalf("imported chronology = started:%v blocked:%v", snapshot.Task.StartedAt, snapshot.Task.BlockedAt)
	}
}
