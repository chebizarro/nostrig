package taskfabric

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The three-agent ceremony under dual-write, hermetically.
//
// Three fields the ceremony records had no V3 representation, so strict shadow
// equivalence refused every mutation carrying one and the ceremony had to run
// with dual-write off (nostrig-i6q): the agent session a dispatch opens, the
// reference-only evidence every step attaches, and the required-but-unanswered
// quality gate the create asks for. This walks the same sequence the live
// ceremony walks and requires each mutation to prepare -- which is to say, to
// project back from V3 to exactly the V2 document the compatibility path
// produced.
//
// It is the hermetic half of the acceptance: `make acceptance-three-agent` runs
// the ceremony itself against real relays with dual-write enabled.
func TestTheCeremonySequencePreparesUnderDualWrite(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	const taskID = "task-ceremony"
	const attemptID = "attempt:ceremony"
	const sessionID = "session:ceremony"

	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": taskID, "title": "ceremony",
		"review_required": true, "quality_required": "true",
		"review_requirements": []string{"reviewer approval", "passing quality"},
	})
	gate := created.Bundle.ResultIssue.GetQualityGate()
	if gate == nil || !gate.Required || gate.State != "pending" {
		t.Fatalf("create projected quality gate = %#v, want required and unanswered", gate)
	}
	if state := checkpointTask(t, created); state.QualityGate == nil || !state.QualityGate.Required ||
		state.QualityGate.State != "pending" || state.QualityGate.Source != "" || state.QualityGate.CheckedAt != nil {
		t.Fatalf("V3 quality gate = %#v, want a requirement nothing answered", state.QualityGate)
	}
	fixture.commit(t, created)

	// A dispatch opens an execution attempt and the agent session it runs in.
	fixture.now = fixture.now.Add(time.Second)
	assigned := fixture.prepare(t, "task/assign", map[string]any{
		"repo_addr": fixture.repository, "task_id": taskID, "assignee": "worker-1",
		"base_event_id":        created.Bundle.CompatibilityEvent.ID.Hex(),
		"execution_attempt_id": attemptID, "agent_session_id": sessionID, "branch": "ceremony",
	})
	sessions := assigned.Bundle.ResultIssue.GetAgentSessions()
	if len(sessions) != 1 || sessions[0].Id != sessionID || sessions[0].Status != "active" {
		t.Fatalf("assign projected sessions = %#v", sessions)
	}
	state := checkpointTask(t, assigned)
	if len(state.AgentSessions) != 1 || state.AgentSessions[0].ID != sessionID ||
		state.AgentSessions[0].Agent != "worker-1" || state.AgentSessions[0].Status != "active" {
		t.Fatalf("V3 agent sessions = %#v", state.AgentSessions)
	}
	if len(state.ExecutionAttempts) != 1 || state.ExecutionAttempts[0].AgentSession != sessionID {
		t.Fatalf("V3 execution attempts = %#v", state.ExecutionAttempts)
	}
	fixture.commit(t, assigned)

	// Blocking records reference-only evidence three times over: on the task,
	// on the checkpoint, and on the execution attempt.
	fixture.now = fixture.now.Add(time.Second)
	blocked := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": taskID,
		"base_event_id": assigned.Bundle.CompatibilityEvent.ID.Hex(),
		"status":        "blocked", "status_reason": "waiting on a relay",
		"blocker_description": "relay-3 restart is required",
		"evidence_ids":        []string{"evidence:blocker:relay-3"},
		"checkpoint_id":       "checkpoint:blocked", "checkpoint_status": "blocked",
		"checkpoint_summary":      "blocked pending recovery",
		"checkpoint_evidence_ids": []string{"evidence:blocker:relay-3"},
		"execution_attempt_id":    attemptID, "attempt_status": "blocked",
		"attempt_evidence_ids": []string{"evidence:blocker:relay-3"},
	})
	state = checkpointTask(t, blocked)
	if len(state.Evidence) != 1 || state.Evidence[0].Reference != "evidence:blocker:relay-3" {
		t.Fatalf("V3 evidence = %#v", state.Evidence)
	}
	if len(state.ExecutionAttempts) != 1 || len(state.ExecutionAttempts[0].Evidence) != 1 ||
		state.ExecutionAttempts[0].Evidence[0].Reference != "evidence:blocker:relay-3" {
		t.Fatalf("V3 attempt evidence = %#v", state.ExecutionAttempts)
	}
	fixture.commit(t, blocked)

	// Completing ends the attempt and the session together, and requests review.
	fixture.now = fixture.now.Add(time.Second)
	completed := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": taskID,
		"base_event_id":        blocked.Bundle.CompatibilityEvent.ID.Hex(),
		"status":               "in_progress",
		"execution_attempt_id": attemptID, "attempt_status": "completed",
		"agent_session_status": "completed", "attempt_commits": []string{"aacb65a"},
		"attempt_evidence_ids": []string{"test:ceremony:pre-review"},
		"request_validation":   true, "reviewer": "reviewer-1",
		"review_requirements": []string{"quality pass"},
	})
	state = checkpointTask(t, completed)
	if len(state.AgentSessions) != 1 || state.AgentSessions[0].Status != "completed" || state.AgentSessions[0].EndedAt == nil {
		t.Fatalf("V3 session after completion = %#v", state.AgentSessions)
	}
	if state.Review == nil || !state.Review.Required || state.Review.State != "requested" {
		t.Fatalf("V3 review = %#v", state.Review)
	}
	fixture.commit(t, completed)

	// Closing attaches acceptance evidence, which is reference-only too. The
	// gate the create required is answered by a trusted source first, exactly
	// as the live ceremony answers it with published quality evidence.
	// Closing approves the review it required, which is an authority decision:
	// the service must hold the review capability to migrate one, exactly as a
	// live reviewer-gated coordinator does.
	fixture.allowCapabilities(materializer.CapabilityMutation, materializer.CapabilityReview)
	fixture.handler.Quality = passingQuality{}
	fixture.now = fixture.now.Add(time.Second)
	closed := fixture.prepare(t, "task/close", map[string]any{
		"repo_addr": fixture.repository, "task_id": taskID,
		"base_event_id":           completed.Bundle.CompatibilityEvent.ID.Hex(),
		"close_reason":            "accepted",
		"acceptance_evidence_ids": []string{"review:ceremony:reviewer-1"},
	})
	state = checkpointTask(t, closed)
	if state.Status != "closed" {
		t.Fatalf("V3 status = %q", state.Status)
	}
	references := map[string]bool{}
	for _, artifact := range state.Evidence {
		references[artifact.Reference] = true
	}
	if !references["evidence:blocker:relay-3"] || !references["review:ceremony:reviewer-1"] {
		t.Fatalf("V3 evidence lost a reference: %#v", state.Evidence)
	}
}

// Which half of the quality family a gate compiles to is decided by whether
// anything answered it.
//
// The compatibility service only ever records the requirement: a decided
// quality state is projected at read time from trusted evidence rather than
// stored on the task. An answered gate still reaches the compiler through
// import, so both halves are compiled and neither is guessed at.
func TestAQualityGateCompilesToTheHalfThatMatchesIt(t *testing.T) {
	base := func(name protocol.OperationName) protocol.Operation {
		return protocol.Operation{Op: name}
	}
	requirement, err := compileQualityGate(base, nil, &beadspb.QualityGate{Required: true, State: "pending"})
	if err != nil || len(requirement) != 1 || requirement[0].Op != protocol.OpQualityRequire {
		t.Fatalf("requirement compiled to %#v (err %v)", requirement, err)
	}
	answer, err := compileQualityGate(base, nil, &beadspb.QualityGate{Required: true, State: "passing", Source: "pstf"})
	if err != nil || len(answer) != 1 || answer[0].Op != protocol.OpQualityRespond {
		t.Fatalf("answer compiled to %#v (err %v)", answer, err)
	}
	// Evidence is something a source produced, so a gate that carries evidence
	// without naming one is refused rather than compiled into a requirement
	// that quietly drops it.
	if _, err := compileQualityGate(base, nil, &beadspb.QualityGate{
		Required: true, State: "pending",
		Evidence: []*beadspb.ArtifactReference{{Kind: "quality", Reference: "run:1"}},
	}); err == nil {
		t.Fatal("a sourceless gate with evidence was compiled")
	}
}

// allowCapabilities widens what the fixture's dual-write migration may do.
func (f *dualWriteCreateFixture) allowCapabilities(capabilities ...materializer.AuthorityCapability) {
	sort.Slice(capabilities, func(i, j int) bool { return capabilities[i] < capabilities[j] })
	decision := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: capabilities}
	f.handler.Ledger.(*RelayLedger).MigrationAuthorization = decision
}

// passingQuality stands in for the trusted quality projection the live
// ceremony reads from published evidence.
type passingQuality struct{}

func (passingQuality) GetQuality(_ context.Context, taskIDs []string) (map[string]QualityResult, error) {
	out := make(map[string]QualityResult, len(taskIDs))
	for _, id := range taskIDs {
		out[id] = QualityResult{State: QualityPassing, Result: QualityPassing}
	}
	return out, nil
}

// checkpointTask decodes the V3 task state one prepared mutation published.
func checkpointTask(t *testing.T, prepared *PreparedIntent) protocol.TaskStateV3 {
	t.Helper()
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(prepared.Bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	return checkpoint.Task
}
