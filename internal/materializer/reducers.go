package materializer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type reducerState struct {
	registers    map[string]*scalarRegister
	sets         map[string]*orSet
	dependencies map[string]*dependencyRegister
	streams      appendStreams
	comments     map[string]*commentState
}

func (m *TaskMaterializer) reduceOperation(node *operationNode, state *reducerState) *Rejection {
	operation := node.context.Operation
	current, err := m.causalLifecycleState(node)
	if err != nil {
		rejection := reject(CodeInvalidValue, false, "derive causal lifecycle state: %v", err)
		return &rejection
	}
	if current.purged {
		rejection := reject(CodeIllegalTransition, false, "purged task is terminal")
		return &rejection
	}
	if current.deletedAt != nil && operation.Op != protocol.OpDeleteRestore && operation.Op != protocol.OpDeletePurgeMarker {
		rejection := reject(CodeIllegalTransition, false, "deleted task only accepts restore or purge-marker operations")
		return &rejection
	}
	switch operation.Op {
	case protocol.OpFieldSet, protocol.OpFieldClear:
		value, clear, rejection := normalizeScalar(operation.Field, operation.Value, operation.Op == protocol.OpFieldClear)
		if rejection.Code != "" {
			return &rejection
		}
		addScalarVersion(state.registers, node, value, clear)
		if operation.Field == "notes" {
			addStreamEntry(state.streams, StreamNote, node, value)
		}
		return nil
	case protocol.OpSetAdd:
		value, rejection := normalizeSetValue(operation.Field, operation.Value)
		if rejection.Code != "" {
			return &rejection
		}
		addSetValue(state.sets, node, operation.Field, operation.ElementID, value)
		return nil
	case protocol.OpSetRemove:
		return removeSetDots(state.sets, m.nodes, node, operation.Field, operation.ElementID, operation.ObservedAdds)
	case protocol.OpDependencyAdd:
		edge, rejection := normalizeDependencyAdd(m.coordinate, operation)
		if rejection.Code != "" {
			return &rejection
		}
		addDependency(state.dependencies, node, edge)
		return nil
	case protocol.OpDependencyRemove:
		return removeDependency(state.dependencies, node, operation.EdgeID)
	case protocol.OpCheckpointAppend:
		return reduceCheckpoint(node, state)
	case protocol.OpLifecycleTransition:
		return m.reduceLifecycle(node, state)
	case protocol.OpClaimRequest, protocol.OpClaimGrant, protocol.OpClaimRelease:
		return m.reduceClaim(node, state)
	case protocol.OpReviewRequest, protocol.OpReviewApprove, protocol.OpReviewReject:
		return reduceReview(node, state)
	case protocol.OpEvidenceAttach:
		return reduceEvidence(node, state)
	case protocol.OpSessionStart, protocol.OpSessionUpdate, protocol.OpSessionEnd:
		return reduceAgentSession(node, state)
	case protocol.OpQualityRequire, protocol.OpQualityRespond:
		return reduceQualityGate(node, state)
	case protocol.OpExecutionStart, protocol.OpExecutionUpdate, protocol.OpExecutionEnd:
		return reduceExecution(node, state)
	case protocol.OpDeleteSoft, protocol.OpDeleteRestore, protocol.OpDeletePurgeMarker:
		return m.reduceDelete(node, state)
	case protocol.OpCommentAppend:
		return reduceComment(node, state)
	case protocol.OpGateRespond:
		return reduceGate(node, state)
	default:
		rejection := reject(CodeWrongMaterializerScope, false, "operation %q does not materialize task state", operation.Op)
		return &rejection
	}
}

func reduceCheckpoint(node *operationNode, state *reducerState) *Rejection {
	var payload CheckpointAppendPayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	if err != nil || !validIdentifier(payload.ID) || strings.TrimSpace(payload.Summary) == "" {
		return rejectionForPayload(node, err, "checkpoint requires id and summary")
	}
	if err := validateArtifacts(payload.Evidence); err != nil {
		return rejectionForPayload(node, err, "invalid checkpoint evidence")
	}
	if payload.AssertedCreatedAt != nil && (node.context.Operation.Import == nil || *payload.AssertedCreatedAt <= 0) {
		rejection := reject(CodeInvalidValue, false, "asserted checkpoint timestamp requires an imported operation and positive Unix seconds")
		return &rejection
	}
	addStreamEntry(state.streams, StreamCheckpoint, node, canonical)
	return nil
}

func (m *TaskMaterializer) reduceLifecycle(node *operationNode, state *reducerState) *Rejection {
	var payload LifecycleTransitionPayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	if err != nil {
		return rejectionForPayload(node, err, "invalid lifecycle transition")
	}
	action, err := normalizeLifecycleAction(payload)
	if err != nil {
		return rejectionForPayload(node, err, "invalid lifecycle transition")
	}
	current, err := m.causalLifecycleState(node)
	if err != nil {
		return rejectionForPayload(node, err, "derive causal lifecycle state")
	}
	if err := validateLifecycleTransition(current, payload, node.context.CreatedAt); err != nil {
		rejection := reject(CodeIllegalTransition, false, "%s payload: %v", node.context.Operation.Op, err)
		return &rejection
	}
	if lifecycleAssertionsPresent(payload) && node.context.Operation.Import == nil {
		rejection := reject(CodeInvalidValue, false, "asserted lifecycle timestamps require an imported operation")
		return &rejection
	}
	if err := validateLifecycleAssertions(payload); err != nil {
		rejection := reject(CodeInvalidValue, false, "%v", err)
		return &rejection
	}
	applyRegisterEffects(state.registers, node, lifecycleEffects(node, payload, action))
	addStreamEntry(state.streams, StreamLifecycle, node, canonical)
	return nil
}

func (m *TaskMaterializer) reduceClaim(node *operationNode, state *reducerState) *Rejection {
	switch node.context.Operation.Op {
	case protocol.OpClaimRequest:
		var payload ClaimRequestPayload
		canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || !validIdentifier(payload.Worker) {
			return rejectionForPayload(node, err, "claim request requires worker")
		}
		addStreamEntry(state.streams, StreamClaim, node, canonical)
	case protocol.OpClaimGrant:
		var payload ClaimGrantPayload
		canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || !validIdentifier(payload.Worker) || !validIdentifier(payload.LeaseID) ||
			payload.ExpiresAt <= node.context.CreatedAt || !isEventID(payload.RequestEventID) {
			return rejectionForPayload(node, err, "claim grant requires worker, lease, future expiry, and request event")
		}
		if err := validateEventIDs(payload.Frontier, false); err != nil {
			return rejectionForPayload(node, err, "claim frontier is invalid")
		}
		if _, causal := node.ancestors[payload.RequestEventID]; !causal {
			rejection := reject(CodeInvalidCausalReference, false, "claim grant does not descend from request %s", payload.RequestEventID)
			return &rejection
		}
		requestNode := m.nodes[payload.RequestEventID]
		var request ClaimRequestPayload
		if requestNode == nil || requestNode.context.Operation.Op != protocol.OpClaimRequest ||
			decodePayload(requestNode.context.Operation.Value, &request) != nil || request.Worker != payload.Worker {
			rejection := reject(CodeInvalidCausalReference, false, "claim grant request does not match worker")
			return &rejection
		}
		for _, frontierID := range payload.Frontier {
			if _, causal := node.ancestors[frontierID]; !causal {
				rejection := reject(CodeInvalidCausalReference, false, "claim frontier event %s is not causal", frontierID)
				return &rejection
			}
		}
		addJSONRegister(state.registers, "assignee", node, payload.Worker, false)
		addJSONRegister(state.registers, "claimed_at", node, node.context.CreatedAt, false)
		if payload.Soft {
			addJSONRegister(state.registers, "assignee_soft", node, json.RawMessage("true"), false)
		}
		addStreamEntry(state.streams, StreamClaim, node, canonical)
	case protocol.OpClaimRelease:
		var payload ClaimReleasePayload
		canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || !validIdentifier(payload.Worker) || !validIdentifier(payload.LeaseID) {
			return rejectionForPayload(node, err, "claim release requires worker and lease")
		}
		current, ok := causalRegisterWinner(state.registers["assignee"], node)
		if !ok || current.clear {
			rejection := reject(CodeIllegalTransition, false, "claim release requires an active causal claim")
			return &rejection
		}
		var assignee string
		if json.Unmarshal(current.value, &assignee) != nil || assignee != payload.Worker {
			rejection := reject(CodeIllegalTransition, false, "claim release worker does not hold the causal claim")
			return &rejection
		}
		addRegisterVersion(state.registers, "assignee", node, json.RawMessage("null"), true)
		addRegisterVersion(state.registers, "claimed_at", node, json.RawMessage("null"), true)
		addRegisterVersion(state.registers, "assignee_soft", node, json.RawMessage("null"), true)
		addStreamEntry(state.streams, StreamClaim, node, canonical)
	}
	return nil
}

func reduceReview(node *operationNode, state *reducerState) *Rejection {
	var review protocol.TaskReview
	var canonical json.RawMessage
	var assertedReviewedAt *int64
	switch node.context.Operation.Op {
	case protocol.OpReviewRequest:
		var payload ReviewRequestPayload
		var err error
		canonical, err = canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || validateUniqueStrings(payload.Requirements, true) != nil {
			return rejectionForPayload(node, err, "review request requires unique requirements")
		}
		if payload.AssertedReviewedAt != nil && *payload.AssertedReviewedAt <= 0 {
			return rejectionForPayload(node, fmt.Errorf("asserted reviewed timestamp must be positive"), "invalid review request")
		}
		assertedReviewedAt = payload.AssertedReviewedAt
		review = protocol.TaskReview{Required: true, Requirements: append([]string(nil), payload.Requirements...), Reviewer: payload.Reviewer, State: "requested"}
	case protocol.OpReviewApprove, protocol.OpReviewReject:
		var payload ReviewDecisionPayload
		var err error
		canonical, err = canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || !validIdentifier(payload.Reviewer) {
			return rejectionForPayload(node, err, "review decision requires reviewer")
		}
		current, ok := causalRegisterWinner(state.registers["review"], node)
		if !ok || json.Unmarshal(current.value, &review) != nil {
			rejection := reject(CodeIllegalTransition, false, "review decision requires a causal review request")
			return &rejection
		}
		if payload.AssertedReviewedAt != nil && *payload.AssertedReviewedAt <= 0 {
			return rejectionForPayload(node, fmt.Errorf("asserted reviewed timestamp must be positive"), "invalid review decision")
		}
		assertedReviewedAt = payload.AssertedReviewedAt
		review.Reviewer = payload.Reviewer
		if node.context.Operation.Op == protocol.OpReviewApprove {
			review.State = "approved"
		} else {
			review.State = "rejected"
		}
	}
	reviewJSON, _ := json.Marshal(review)
	addRegisterVersion(state.registers, "review", node, reviewJSON, false)
	if node.context.Operation.Import != nil {
		if assertedReviewedAt == nil {
			addRegisterVersion(state.registers, "reviewed_at", node, json.RawMessage("null"), true)
		} else {
			addJSONRegister(state.registers, "reviewed_at", node, *assertedReviewedAt, false)
		}
	} else {
		if assertedReviewedAt != nil {
			return rejectionForPayload(node, fmt.Errorf("asserted reviewed timestamp requires import metadata"), "invalid review operation")
		}
		addJSONRegister(state.registers, "reviewed_at", node, node.context.CreatedAt, false)
	}
	addStreamEntry(state.streams, StreamReview, node, canonical)
	return nil
}

func reduceEvidence(node *operationNode, state *reducerState) *Rejection {
	var payload EvidenceAttachPayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	artifact := protocol.TaskArtifact(payload)
	if err != nil || validateArtifact(artifact) != nil {
		return rejectionForPayload(node, err, "evidence attachment requires a valid artifact")
	}
	artifactJSON, _ := json.Marshal(artifact)
	addSetValue(state.sets, node, "evidence", node.context.EventID, artifactJSON)
	addStreamEntry(state.streams, StreamEvidence, node, canonical)
	return nil
}

func reduceExecution(node *operationNode, state *reducerState) *Rejection {
	var payload ExecutionPayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	if err != nil || !validIdentifier(payload.ID) || validateUniqueStrings(payload.Commits, false) != nil ||
		validateUniqueStrings(payload.PullRequests, false) != nil || validateArtifacts(payload.Patches) != nil || validateArtifacts(payload.Evidence) != nil {
		return rejectionForPayload(node, err, "execution payload is invalid")
	}
	field := "execution_attempts/" + payload.ID
	var execution protocol.TaskExecution
	switch node.context.Operation.Op {
	case protocol.OpExecutionStart:
		execution = protocol.TaskExecution{
			ID: payload.ID, Agent: payload.Agent, AgentSession: payload.AgentSession,
			Status: payload.Status, Branch: payload.Branch,
		}
		if execution.Status == "" {
			execution.Status = "started"
		}
		startedAt := node.context.CreatedAt
		if payload.AssertedStartedAt != nil {
			if node.context.Operation.Import == nil || *payload.AssertedStartedAt <= 0 {
				return rejectionForPayload(node, fmt.Errorf("asserted execution start requires imported positive Unix seconds"), "execution payload is invalid")
			}
			startedAt = *payload.AssertedStartedAt
		}
		execution.StartedAt = &startedAt
	case protocol.OpExecutionUpdate, protocol.OpExecutionEnd:
		current, ok := causalRegisterWinner(state.registers[field], node)
		if !ok || json.Unmarshal(current.value, &execution) != nil {
			rejection := reject(CodeIllegalTransition, false, "%s requires a causal execution/start", node.context.Operation.Op)
			return &rejection
		}
		mergeExecution(&execution, payload)
		if node.context.Operation.Op == protocol.OpExecutionEnd {
			if execution.Status == "" || execution.Status == "started" {
				execution.Status = "ended"
			}
			endedAt := node.context.CreatedAt
			if payload.AssertedEndedAt != nil {
				if node.context.Operation.Import == nil || *payload.AssertedEndedAt <= 0 {
					return rejectionForPayload(node, fmt.Errorf("asserted execution end requires imported positive Unix seconds"), "execution payload is invalid")
				}
				endedAt = *payload.AssertedEndedAt
			}
			execution.EndedAt = &endedAt
		}
	}
	executionJSON, _ := json.Marshal(execution)
	addRegisterVersion(state.registers, field, node, executionJSON, false)
	addStreamEntry(state.streams, StreamExecution, node, canonical)
	return nil
}

// reduceAgentSession maintains one register per session, exactly as the
// execution family maintains one per attempt.
//
// The session is the longer-lived of the two: an agent starts one, works one or
// more attempts inside it, and ends it. Ending is its own operation rather than
// a status an update happens to carry, so the instant a session ended is stated
// by the operation that ended it instead of inferred later.
func reduceAgentSession(node *operationNode, state *reducerState) *Rejection {
	var payload AgentSessionPayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	if err != nil || !validIdentifier(payload.ID) {
		return rejectionForPayload(node, err, "agent session payload is invalid")
	}
	if payload.Transcript != nil {
		if err := validateArtifact(*payload.Transcript); err != nil {
			return rejectionForPayload(node, err, "agent session transcript is invalid")
		}
	}
	field := "agent_sessions/" + payload.ID
	var session protocol.TaskAgentSession
	switch node.context.Operation.Op {
	case protocol.OpSessionStart:
		session = protocol.TaskAgentSession{ID: payload.ID, Agent: payload.Agent, Status: payload.Status}
		if session.Status == "" {
			session.Status = "active"
		}
		startedAt := node.context.CreatedAt
		if payload.AssertedStartedAt != nil {
			if node.context.Operation.Import == nil || *payload.AssertedStartedAt <= 0 {
				return rejectionForPayload(node, fmt.Errorf("asserted session start requires imported positive Unix seconds"), "agent session payload is invalid")
			}
			startedAt = *payload.AssertedStartedAt
		}
		session.StartedAt = &startedAt
		session.Transcript = cloneArtifactPointer(payload.Transcript)
	case protocol.OpSessionUpdate, protocol.OpSessionEnd:
		current, ok := causalRegisterWinner(state.registers[field], node)
		if !ok || json.Unmarshal(current.value, &session) != nil {
			rejection := reject(CodeIllegalTransition, false, "%s requires a causal session/start", node.context.Operation.Op)
			return &rejection
		}
		if payload.Agent != "" {
			session.Agent = payload.Agent
		}
		if payload.Status != "" {
			session.Status = payload.Status
		}
		if payload.Transcript != nil {
			session.Transcript = cloneArtifactPointer(payload.Transcript)
		}
		if node.context.Operation.Op == protocol.OpSessionEnd {
			if session.Status == "" || session.Status == "active" {
				session.Status = "ended"
			}
			endedAt := node.context.CreatedAt
			if payload.AssertedEndedAt != nil {
				if node.context.Operation.Import == nil || *payload.AssertedEndedAt <= 0 {
					return rejectionForPayload(node, fmt.Errorf("asserted session end requires imported positive Unix seconds"), "agent session payload is invalid")
				}
				endedAt = *payload.AssertedEndedAt
			}
			session.EndedAt = &endedAt
		}
	}
	sessionJSON, _ := json.Marshal(session)
	addRegisterVersion(state.registers, field, node, sessionJSON, false)
	addStreamEntry(state.streams, StreamSession, node, canonical)
	return nil
}

// reduceQualityGate records a quality requirement or its answer.
//
// The two differ in what they may claim. A requirement says the gate is
// required and unanswered: it carries no source, no evidence, and no checked
// instant, because nothing has checked anything. An answer names the source
// that decided and is stamped with when it did.
func reduceQualityGate(node *operationNode, state *reducerState) *Rejection {
	var payload QualityGatePayload
	canonical, err := canonicalPayload(node.context.Operation.Value, &payload)
	if err != nil || strings.TrimSpace(payload.State) == "" || validateArtifacts(payload.Evidence) != nil {
		return rejectionForPayload(node, err, "quality gate requires a state and valid evidence")
	}
	gate := protocol.TaskQualityGate{Required: true, State: payload.State, Reason: payload.Reason}
	if node.context.Operation.Op == protocol.OpQualityRequire {
		if strings.TrimSpace(payload.Source) != "" || len(payload.Evidence) != 0 {
			rejection := reject(CodeInvalidValue, false, "a quality requirement has no source or evidence; use quality/respond")
			return &rejection
		}
	} else {
		if strings.TrimSpace(payload.Source) == "" {
			rejection := reject(CodeInvalidValue, false, "a quality response requires the source that decided")
			return &rejection
		}
		checkedAt := node.context.CreatedAt
		gate.Source, gate.CheckedAt, gate.Evidence = payload.Source, &checkedAt, cloneArtifacts(payload.Evidence)
	}
	gateJSON, _ := json.Marshal(gate)
	addRegisterVersion(state.registers, "quality_gate", node, gateJSON, false)
	addStreamEntry(state.streams, StreamQuality, node, canonical)
	return nil
}

func cloneArtifactPointer(artifact *protocol.TaskArtifact) *protocol.TaskArtifact {
	if artifact == nil {
		return nil
	}
	copy := *artifact
	return &copy
}

func mergeExecution(execution *protocol.TaskExecution, payload ExecutionPayload) {
	if payload.Agent != "" {
		execution.Agent = payload.Agent
	}
	if payload.AgentSession != "" {
		execution.AgentSession = payload.AgentSession
	}
	if payload.Status != "" {
		execution.Status = payload.Status
	}
	if payload.Branch != "" {
		execution.Branch = payload.Branch
	}
	if payload.Commits != nil {
		execution.Commits = append([]string(nil), payload.Commits...)
	}
	if payload.Patches != nil {
		execution.Patches = cloneArtifacts(payload.Patches)
	}
	if payload.PullRequests != nil {
		execution.PullRequests = append([]string(nil), payload.PullRequests...)
	}
	if payload.Evidence != nil {
		execution.Evidence = cloneArtifacts(payload.Evidence)
	}
	if payload.StatusReason != "" {
		execution.StatusReason = payload.StatusReason
	}
}

func (m *TaskMaterializer) reduceDelete(node *operationNode, state *reducerState) *Rejection {
	var canonical json.RawMessage
	current, err := m.causalLifecycleState(node)
	if err != nil {
		return rejectionForPayload(node, err, "derive causal delete state")
	}
	switch node.context.Operation.Op {
	case protocol.OpDeleteSoft:
		var payload DeleteSoftPayload
		canonical, err = canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || (payload.RecoverUntil != nil && *payload.RecoverUntil <= node.context.CreatedAt) {
			return rejectionForPayload(node, err, "delete recovery deadline must be in the future")
		}
		addJSONRegister(state.registers, "deleted_at", node, node.context.CreatedAt, false)
		if payload.RecoverUntil != nil {
			addJSONRegister(state.registers, "recover_until", node, *payload.RecoverUntil, false)
		} else {
			addJSONRegister(state.registers, "recover_until", node, nil, true)
		}
	case protocol.OpDeleteRestore:
		var payload DeleteRestorePayload
		canonical, err = canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil {
			return rejectionForPayload(node, err, "invalid delete restore payload")
		}
		if current.deletedAt == nil {
			rejection := reject(CodeIllegalTransition, false, "delete/restore requires an active causal delete/soft")
			return &rejection
		}
		if current.recoverUntil != nil && node.context.CreatedAt >= *current.recoverUntil {
			rejection := reject(CodeIllegalTransition, false, "delete recovery deadline has elapsed")
			return &rejection
		}
		addRegisterVersion(state.registers, "deleted_at", node, json.RawMessage("null"), true)
		addRegisterVersion(state.registers, "recover_until", node, json.RawMessage("null"), true)
	case protocol.OpDeletePurgeMarker:
		var payload PurgeMarkerPayload
		canonical, err = canonicalPayload(node.context.Operation.Value, &payload)
		if err != nil || strings.TrimSpace(payload.Reason) == "" {
			return rejectionForPayload(node, err, "purge marker requires reason")
		}
		if current.deletedAt == nil {
			rejection := reject(CodeIllegalTransition, false, "purge marker requires an active causal delete/soft")
			return &rejection
		}
		if current.recoverUntil == nil {
			rejection := reject(CodeIllegalTransition, false, "purge marker requires a recovery deadline")
			return &rejection
		}
		if node.context.CreatedAt < *current.recoverUntil {
			rejection := reject(CodeIllegalTransition, false, "purge marker recovery period has not elapsed")
			return &rejection
		}
		applyRegisterEffects(state.registers, node, purgeEffects(node))
	}
	addStreamEntry(state.streams, StreamDelete, node, canonical)
	return nil
}

func reduceGate(node *operationNode, state *reducerState) *Rejection {
	response, canonical, err := protocol.CanonicalGateResponseV1(node.context.Operation.Value)
	if err != nil {
		return rejectionForPayload(node, err, "invalid canonical gate response")
	}
	checkedAt := node.context.CreatedAt
	gate := protocol.TaskQualityGate{
		Required: true, State: string(response.Decision), Source: node.context.Signer,
		Reason: response.Detail, CheckedAt: &checkedAt,
	}
	gateJSON, _ := json.Marshal(gate)
	addRegisterVersion(state.registers, "quality_gate", node, gateJSON, false)
	addStreamEntry(state.streams, StreamGate, node, canonical)
	return nil
}

func addJSONRegister(registers map[string]*scalarRegister, field string, node *operationNode, value any, clear bool) {
	if clear {
		addRegisterVersion(registers, field, node, json.RawMessage("null"), true)
		return
	}
	raw, _ := json.Marshal(value)
	addRegisterVersion(registers, field, node, raw, false)
}

func causalRegisterWinner(register *scalarRegister, node *operationNode) (scalarVersion, bool) {
	if register == nil {
		return scalarVersion{}, false
	}
	var candidates []scalarVersion
	for eventID, candidate := range register.candidates {
		if _, causal := node.ancestors[eventID]; causal {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return scalarVersion{}, false
	}
	sort.Slice(candidates, func(i, j int) bool { return compareVersion(candidates[i].ref, candidates[j].ref) > 0 })
	return candidates[0], true
}

func rejectionForPayload(node *operationNode, err error, message string) *Rejection {
	if err != nil {
		message = fmt.Sprintf("%s: %v", message, err)
	}
	rejection := reject(CodeInvalidValue, false, "%s payload: %s", node.context.Operation.Op, message)
	return &rejection
}

func isEventID(value string) bool {
	return validateEventIDs([]string{value}, true) == nil
}
