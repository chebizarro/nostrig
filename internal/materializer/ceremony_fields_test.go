package materializer

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// An agent session is written by its own family, exactly as an execution
// attempt is. Before nostrig-i6q the state declared sessions and nothing could
// write one, so every dispatch that named a session projected a task V3 could
// not reproduce.
func TestAgentSessionFamilyStartsUpdatesAndEnds(t *testing.T) {
	m := newTestMaterializer(t)
	start := payloadEvent(t, "session-start", 100, protocol.DomainTask, protocol.OpSessionStart,
		AgentSessionPayload{ID: "session-1", Agent: "agent-a"})
	requireStatus(t, m.Apply(start, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.AgentSessions) != 1 {
		t.Fatalf("sessions = %#v", snapshot.Task.AgentSessions)
	}
	session := snapshot.Task.AgentSessions[0]
	if session.ID != "session-1" || session.Agent != "agent-a" || session.Status != "active" ||
		session.StartedAt == nil || *session.StartedAt != 100 || session.EndedAt != nil {
		t.Fatalf("started session = %#v", session)
	}

	update := payloadEvent(t, "session-update", 110, protocol.DomainTask, protocol.OpSessionUpdate,
		AgentSessionPayload{ID: "session-1", Status: "paused"}, start.ID.Hex())
	requireStatus(t, m.Apply(update, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.AgentSessions[0].Status != "paused" || snapshot.Task.AgentSessions[0].EndedAt != nil {
		t.Fatalf("updated session = %#v", snapshot.Task.AgentSessions[0])
	}

	end := payloadEvent(t, "session-end", 120, protocol.DomainTask, protocol.OpSessionEnd,
		AgentSessionPayload{ID: "session-1", Status: "completed"}, update.ID.Hex())
	requireStatus(t, m.Apply(end, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	ended := snapshot.Task.AgentSessions[0]
	if ended.Status != "completed" || ended.EndedAt == nil || *ended.EndedAt != 120 {
		t.Fatalf("ended session = %#v", ended)
	}
}

// A session that was never started cannot be updated: the register a merge
// would read does not exist, and inventing one would fabricate a session.
func TestAgentSessionUpdateRequiresACausalStart(t *testing.T) {
	m := newTestMaterializer(t)
	update := payloadEvent(t, "session-update", 100, protocol.DomainTask, protocol.OpSessionUpdate,
		AgentSessionPayload{ID: "session-1", Status: "paused"})
	requireCode(t, m.Apply(update, allowMutation()), CodeIllegalTransition)
}

// A quality requirement and a quality answer are different statements.
func TestQualityRequirementIsNotAnAnswer(t *testing.T) {
	m := newTestMaterializer(t)
	require := payloadEvent(t, "quality-require", 100, protocol.DomainTask, protocol.OpQualityRequire,
		QualityGatePayload{State: "pending"})
	requireStatus(t, m.Apply(require, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	gate := snapshot.Task.QualityGate
	if gate == nil || !gate.Required || gate.State != "pending" || gate.Source != "" || gate.CheckedAt != nil {
		t.Fatalf("required gate = %#v, want a requirement nothing has answered", gate)
	}

	respond := payloadEvent(t, "quality-respond", 110, protocol.DomainTask, protocol.OpQualityRespond,
		QualityGatePayload{State: "passing", Source: "pstf"}, require.ID.Hex())
	// Answering is an authority decision, so it needs the gate capability;
	// requiring an answer is not and does not.
	requireCode(t, m.Apply(respond, allowMutation()), CodeAuthorityMissing)
	m = newTestMaterializer(t)
	requireStatus(t, m.Apply(require, allowMutation()), StatusApplied)
	requireStatus(t, m.Apply(respond, allowCapabilities(CapabilityGate, CapabilityMutation)), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	answered := snapshot.Task.QualityGate
	if answered == nil || answered.State != "passing" || answered.Source != "pstf" ||
		answered.CheckedAt == nil || *answered.CheckedAt != 110 {
		t.Fatalf("answered gate = %#v", answered)
	}
}

// Each half refuses to be the other: a requirement cannot name a source it does
// not have, and an answer cannot omit the source that decided.
func TestQualityGateHalvesRefuseEachOthersShape(t *testing.T) {
	m := newTestMaterializer(t)
	sourced := payloadEvent(t, "quality-require-sourced", 100, protocol.DomainTask, protocol.OpQualityRequire,
		QualityGatePayload{State: "passing", Source: "pstf"})
	requireCode(t, m.Apply(sourced, allowMutation()), CodeInvalidValue)

	m = newTestMaterializer(t)
	unsourced := payloadEvent(t, "quality-respond-unsourced", 100, protocol.DomainTask, protocol.OpQualityRespond,
		QualityGatePayload{State: "passing"})
	requireCode(t, m.Apply(unsourced, allowCapabilities(CapabilityGate, CapabilityMutation)), CodeInvalidValue)
}

// Evidence that names something outside this protocol is recorded as what it
// is. A reference artifact has no location and no digest, and inventing either
// would have produced a content address that addresses no content.
func TestReferenceArtifactsAreValidEvidence(t *testing.T) {
	m := newTestMaterializer(t)
	attach := payloadEvent(t, "evidence-reference", 100, protocol.DomainTask, protocol.OpEvidenceAttach,
		EvidenceAttachPayload{Kind: "evidence", Reference: "evidence:blocker:relay-3"})
	requireStatus(t, m.Apply(attach, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if len(snapshot.Task.Evidence) != 1 || snapshot.Task.Evidence[0].Reference != "evidence:blocker:relay-3" ||
		snapshot.Task.Evidence[0].URL != "" || snapshot.Task.Evidence[0].SHA256 != "" {
		t.Fatalf("evidence = %#v", snapshot.Task.Evidence)
	}
}

// The content-addressed form is unweakened: whenever an artifact claims a
// location it must still claim the digest that makes the location verifiable,
// and a half-stated content address is neither form.
func TestContentAddressedArtifactsStillRequireTheirDigest(t *testing.T) {
	for _, artifact := range []protocol.TaskArtifact{
		{URL: "https://example.test/log"},
		{URL: "https://example.test/log", SHA256: "abc"},
		{SHA256: "aa"},
		{Reference: "ref", SizeBytes: 12},
		{},
	} {
		if err := validateArtifact(artifact); err == nil {
			t.Errorf("artifact %#v was accepted", artifact)
		}
	}
	valid := protocol.TaskArtifact{
		URL: "https://example.test/log", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	if err := validateArtifact(valid); err != nil {
		t.Errorf("content-addressed artifact was refused: %v", err)
	}
	if err := validateArtifact(protocol.TaskArtifact{Kind: "acceptance", Reference: "review:task:gus"}); err != nil {
		t.Errorf("reference artifact was refused: %v", err)
	}
}
