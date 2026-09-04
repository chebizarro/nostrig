package materializer

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func allowCapabilities(capabilities ...AuthorityCapability) AuthorizationDecision {
	capabilities = append([]AuthorityCapability(nil), capabilities...)
	sort.Slice(capabilities, func(i, j int) bool { return capabilities[i] < capabilities[j] })
	return AuthorizationDecision{Outcome: AuthorizationAllow, Capabilities: capabilities}
}

func TestLifecycleReducerUpdatesFieldsAtomicallyAndEnforcesProtection(t *testing.T) {
	m := newTestMaterializer(t)
	transition := payloadEvent(t, "lifecycle", 100, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "in_progress", StatusCategory: protocol.StatusStarted, WorkflowStateID: "started", Reason: "work"})
	protected := allowMutation()
	protected.ProtectedTransition = true
	requireCode(t, m.Apply(transition, protected), CodeAuthorityMissing)
	if m.StateInfo().AppliedCount != 0 {
		t.Fatal("unauthorized transition mutated state")
	}

	m = newTestMaterializer(t)
	allowed := allowCapabilities(CapabilityMutation, CapabilityProtectedTransition)
	allowed.ProtectedTransition = true
	requireStatus(t, m.Apply(transition, allowed), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Status != "in_progress" || snapshot.Task.StatusCategory != protocol.StatusStarted ||
		snapshot.Task.WorkflowStateID != "started" || snapshot.Task.StartedAt == nil || *snapshot.Task.StartedAt != 100 {
		t.Fatalf("lifecycle task = %#v", snapshot.Task)
	}
}

func TestClaimRequestGrantReleaseRequiresCoordination(t *testing.T) {
	m := newTestMaterializer(t)
	request := payloadEvent(t, "claim-request", 10, protocol.DomainTask, protocol.OpClaimRequest, ClaimRequestPayload{Worker: "agent"})
	requireStatus(t, m.Apply(request, allowMutation()), StatusApplied)
	grantPayload := ClaimGrantPayload{Worker: "agent", LeaseID: "lease-1", ExpiresAt: 100, RequestEventID: request.ID.Hex(), Frontier: []string{request.ID.Hex()}}
	grant := payloadEvent(t, "claim-grant", 20, protocol.DomainTask, protocol.OpClaimGrant, grantPayload, request.ID.Hex())
	requireCode(t, m.Apply(grant, allowMutation()), CodeAuthorityMissing)

	m = newTestMaterializer(t)
	requireStatus(t, m.Apply(request, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(grant, allowCapabilities(CapabilityCoordination, CapabilityMutation)), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Assignee != "agent" || snapshot.Task.ClaimedAt == nil || *snapshot.Task.ClaimedAt != 20 {
		t.Fatalf("claim task = %#v", snapshot.Task)
	}
	release := payloadEvent(t, "claim-release", 30, protocol.DomainTask, protocol.OpClaimRelease,
		ClaimReleasePayload{Worker: "agent", LeaseID: "lease-1"}, grant.ID.Hex())
	requireStatus(t, m.Apply(release, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Assignee != "" || snapshot.Task.ClaimedAt != nil || len(m.AppendEntries(StreamClaim)) != 3 {
		t.Fatalf("released task = %#v stream=%#v", snapshot.Task, m.AppendEntries(StreamClaim))
	}
}

func TestReviewAndGateReducersRequireCapabilities(t *testing.T) {
	m := newTestMaterializer(t)
	request := payloadEvent(t, "review-request", 10, protocol.DomainTask, protocol.OpReviewRequest,
		ReviewRequestPayload{Requirements: []string{"tests"}})
	requireStatus(t, m.Apply(request, allowMutation()), StatusApplied)
	approve := payloadEvent(t, "review-approve", 20, protocol.DomainTask, protocol.OpReviewApprove,
		ReviewDecisionPayload{Reviewer: "reviewer"}, request.ID.Hex())
	requireCode(t, m.Apply(approve, allowMutation()), CodeAuthorityMissing)

	m = newTestMaterializer(t)
	m.Apply(request, allowMutation())
	requireStatus(t, m.Apply(approve, allowCapabilities(CapabilityMutation, CapabilityReview)), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Review == nil || snapshot.Task.Review.State != "approved" || snapshot.Task.Review.Reviewer != "reviewer" {
		t.Fatalf("review = %#v", snapshot.Task.Review)
	}

	gate := payloadEvent(t, "gate", 30, protocol.DomainGate, protocol.OpGateRespond,
		protocol.GateResponseV1{
			Schema: protocol.SchemaGateResponseV1, RunID: "run-1", GateID: "gate-1",
			Decision: protocol.GateDecisionApproved, Detail: "all gates green",
			ExpectedProofRevision: strings.Repeat("c", 64),
		}, approve.ID.Hex())
	requireCode(t, m.Apply(gate, allowMutation()), CodeAuthorityMissing)

	// Exercise the reducer after authority rather than stopping at the guard.
	// GateResponseV1 is the only wire shape: the task register is its current
	// summary, while the gate stream retains the run/gate/proof identity.
	m = newTestMaterializer(t)
	requireStatus(t, m.Apply(gate, allowCapabilities(CapabilityGate, CapabilityMutation)), StatusPendingParent)
	requireStatus(t, m.Apply(request, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(approve, allowCapabilities(CapabilityMutation, CapabilityReview)), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	quality := snapshot.Task.QualityGate
	if quality == nil || !quality.Required || quality.State != "approved" || quality.Source != gate.PubKey.Hex() ||
		quality.Reason != "all gates green" || quality.CheckedAt == nil || *quality.CheckedAt != 30 || len(quality.Evidence) != 0 {
		t.Fatalf("canonical gate response projection = %#v", quality)
	}
	validated, err := protocol.ValidateOperationEvent(gate)
	if err != nil {
		t.Fatal(err)
	}
	entries := m.AppendEntries(StreamGate)
	if len(entries) != 1 || string(entries[0].Value) != string(validated.Value) {
		t.Fatalf("gate stream = %#v, want canonical value %s", entries, validated.Value)
	}

	rejected := payloadEvent(t, "gate-rejected", 31, protocol.DomainGate, protocol.OpGateRespond,
		protocol.GateResponseV1{
			Schema: protocol.SchemaGateResponseV1, RunID: "run-1", GateID: "gate-1",
			Decision: protocol.GateDecisionRejected,
		}, gate.ID.Hex())
	requireStatus(t, m.Apply(rejected, allowCapabilities(CapabilityGate, CapabilityMutation)), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	quality = snapshot.Task.QualityGate
	if quality == nil || quality.State != "rejected" || quality.Source != rejected.PubKey.Hex() ||
		quality.Reason != "" || quality.CheckedAt == nil || *quality.CheckedAt != 31 {
		t.Fatalf("rejected canonical gate response projection = %#v", quality)
	}
}

func TestExecutionReducersRequireCausalStartAndDeriveTimes(t *testing.T) {
	m := newTestMaterializer(t)
	start := payloadEvent(t, "execution-start", 10, protocol.DomainTask, protocol.OpExecutionStart,
		ExecutionPayload{ID: "attempt-1", Agent: "agent", Branch: "feature"})
	update := payloadEvent(t, "execution-update", 20, protocol.DomainTask, protocol.OpExecutionUpdate,
		ExecutionPayload{ID: "attempt-1", Status: "running", Commits: []string{"abc"}}, start.ID.Hex())
	end := payloadEvent(t, "execution-end", 30, protocol.DomainTask, protocol.OpExecutionEnd,
		ExecutionPayload{ID: "attempt-1", Status: "succeeded"}, update.ID.Hex())
	for _, event := range []*gonostr.Event{start, update, end} {
		requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	}
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.ExecutionAttempts) != 1 {
		t.Fatalf("attempts = %#v", snapshot.Task.ExecutionAttempts)
	}
	attempt := snapshot.Task.ExecutionAttempts[0]
	if attempt.Status != "succeeded" || attempt.StartedAt == nil || *attempt.StartedAt != 10 ||
		attempt.EndedAt == nil || *attempt.EndedAt != 30 || !reflect.DeepEqual(attempt.Commits, []string{"abc"}) {
		t.Fatalf("attempt = %#v", attempt)
	}

	orphan := newTestMaterializer(t)
	requireCode(t, orphan.Apply(payloadEvent(t, "orphan-update", 1, protocol.DomainTask, protocol.OpExecutionUpdate,
		ExecutionPayload{ID: "missing", Status: "running"}), allowMutation()), CodeIllegalTransition)
}

func TestDeleteRestoreAndPurgeMarkerAreAuditPreserving(t *testing.T) {
	m := newTestMaterializer(t)
	recoverUntil := int64(100)
	soft := payloadEvent(t, "delete-soft", 10, protocol.DomainTask, protocol.OpDeleteSoft,
		DeleteSoftPayload{Reason: "cleanup", RecoverUntil: &recoverUntil})
	requireStatus(t, m.Apply(soft, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.DeletedAt == nil || *snapshot.Task.DeletedAt != 10 || snapshot.Task.RecoverUntil == nil || *snapshot.Task.RecoverUntil != 100 {
		t.Fatalf("deleted task = %#v", snapshot.Task)
	}
	restore := payloadEvent(t, "delete-restore", 20, protocol.DomainTask, protocol.OpDeleteRestore, DeleteRestorePayload{Reason: "needed"}, soft.ID.Hex())
	requireStatus(t, m.Apply(restore, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.DeletedAt != nil || snapshot.Task.RecoverUntil != nil {
		t.Fatalf("restored task = %#v", snapshot.Task)
	}

	recoverAgainUntil := int64(40)
	softAgain := payloadEvent(t, "delete-soft-again", 30, protocol.DomainTask, protocol.OpDeleteSoft,
		DeleteSoftPayload{Reason: "cleanup", RecoverUntil: &recoverAgainUntil}, restore.ID.Hex())
	requireStatus(t, m.Apply(softAgain, allowMutation()), StatusApplied)
	purge := payloadEvent(t, "purge-denied", 40, protocol.DomainTask, protocol.OpDeletePurgeMarker, PurgeMarkerPayload{Reason: "policy"}, softAgain.ID.Hex())
	requireCode(t, m.Apply(purge, allowCapabilities(CapabilityMutation, CapabilityPurge)), CodeAuthorityMissing)
	purge = payloadEvent(t, "purge-allowed", 40, protocol.DomainTask, protocol.OpDeletePurgeMarker, PurgeMarkerPayload{Reason: "policy"}, softAgain.ID.Hex())
	requireStatus(t, m.Apply(purge, allowCapabilities(CapabilityCoordination, CapabilityMutation, CapabilityPurge)), StatusApplied)
	if len(m.AppendEntries(StreamDelete)) != 4 {
		t.Fatalf("delete stream = %#v", m.AppendEntries(StreamDelete))
	}
}

func TestMalformedDedicatedReducerDoesNotPartiallyMutate(t *testing.T) {
	m := newTestMaterializer(t)
	bad := testEvent(t, "bad-lifecycle", 1, protocol.Operation{
		Op:    protocol.OpLifecycleTransition,
		Value: json.RawMessage(`{"status":"open","status_category":"unstarted","future":true}`),
	})
	requireCode(t, m.Apply(bad, allowMutation()), CodeInvalidValue)
	if m.StateInfo().AppliedCount != 0 || len(m.AppendEntries(StreamLifecycle)) != 0 {
		t.Fatal("malformed lifecycle partially mutated state")
	}
}

func TestMixedWorkItem2ReducersConvergeAcrossEveryPermutation(t *testing.T) {
	left := setAddEvent(t, "mixed-left", 10, "labels", "color", `"red"`)
	right := setAddEvent(t, "mixed-right", 20, "labels", "color", `"blue"`)
	removeLeft := setRemoveEvent(t, "mixed-remove", 30, "labels", "color", []string{left.ID.Hex()}, []string{left.ID.Hex()})
	edge := dependencyAddEvent(t, "mixed-edge", 15, protocol.DependencyEdge{ID: "edge", Source: "task-1", Target: "task-2", Type: "blocks"})
	comment := payloadEvent(t, "mixed-comment", 25, protocol.DomainComment, protocol.OpCommentAppend, protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "comment"})
	events := []*gonostr.Event{left, right, removeLeft, edge, comment}

	var baselineSnapshot, baselineConflicts, baselineComments []byte
	permutations := 0
	forEachPermutation(events, func(permutation []*gonostr.Event) {
		m := newTestMaterializer(t)
		for _, event := range permutation {
			result := m.Apply(event, allowMutation())
			if result.Status != StatusApplied && result.Status != StatusPendingParent {
				t.Fatalf("mixed permutation rejected %s: %#v", event.ID.Hex(), result.Rejection)
			}
		}
		snapshot, err := snapshotForReducerTest(m)
		if err != nil {
			t.Fatal(err)
		}
		snapshotJSON, _ := json.Marshal(snapshot)
		conflictsJSON, _ := json.Marshal(m.Conflicts())
		commentsJSON, _ := json.Marshal(m.AppendEntries(StreamComment))
		if permutations == 0 {
			baselineSnapshot, baselineConflicts, baselineComments = snapshotJSON, conflictsJSON, commentsJSON
		} else if string(snapshotJSON) != string(baselineSnapshot) || string(conflictsJSON) != string(baselineConflicts) || string(commentsJSON) != string(baselineComments) {
			t.Fatalf("mixed permutation diverged\nsnapshot=%s\nwant=%s\nconflicts=%s\nwant=%s\ncomments=%s\nwant=%s",
				snapshotJSON, baselineSnapshot, conflictsJSON, baselineConflicts, commentsJSON, baselineComments)
		}
		permutations++
	})
	if permutations != 120 {
		t.Fatalf("permutations = %d, want 120", permutations)
	}
}

func TestDedicatedEvidenceDerivesActorAndTimestampFromOuterEvent(t *testing.T) {
	m := newTestMaterializer(t)
	artifact := protocol.TaskArtifact{URL: "https://example.test/" + strings.Repeat("b", 64), SHA256: strings.Repeat("b", 64)}
	event := payloadEvent(t, "evidence-outer", 42, protocol.DomainTask, protocol.OpEvidenceAttach, EvidenceAttachPayload(artifact))
	requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
	entries := m.AppendEntries(StreamEvidence)
	if len(entries) != 1 || entries[0].Version.CreatedAt != 42 || entries[0].Version.Signer != event.PubKey.Hex() {
		t.Fatalf("evidence entry = %#v", entries)
	}
}
