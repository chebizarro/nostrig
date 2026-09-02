package materializer

import (
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskMaterializer owns the deterministic in-memory fold for one task. It is
// intentionally not goroutine-safe.
type TaskMaterializer struct {
	coordinate TaskCoordinate
	config     Config

	nodes        map[string]*operationNode
	pending      map[string]*pendingRecord
	rejected     map[string]rejectedRecord
	frontier     []string
	registers    map[string]*scalarRegister
	sets         map[string]*orSet
	dependencies map[string]*dependencyRegister
	streams      appendStreams
	comments     map[string]*commentState

	// legacyCommentBaseline is the checkpoint count not represented by replayed
	// V3 comment creates. Checkpoint-only restores retain the whole count here.
	legacyCommentBaseline int32

	// checkpoint-only restore state. Exact replay bases reconstruct reducer
	// provenance and leave baseTask nil.
	baseTask       *protocol.TaskStateV3
	baseConflicts  []protocol.FieldConflict
	basePolicy     string
	basePolicyID   string
	seedAnchors    map[string]struct{}
	boundedRestore bool
}

// NewTask constructs an empty per-task materializer.
func NewTask(coordinate TaskCoordinate, config Config) (*TaskMaterializer, error) {
	if err := validTaskCoordinate(coordinate); err != nil {
		return nil, &Error{Code: CodeCoordinateMismatch, Message: err.Error()}
	}
	if strings.TrimSpace(config.ProtocolVersion) == "" || strings.TrimSpace(config.MaterializerVersion) == "" {
		return nil, &Error{Code: CodeInvalidValue, Message: "protocol and materializer versions are required"}
	}
	return &TaskMaterializer{
		coordinate:   coordinate,
		config:       config,
		nodes:        make(map[string]*operationNode),
		pending:      make(map[string]*pendingRecord),
		rejected:     make(map[string]rejectedRecord),
		frontier:     make([]string, 0),
		registers:    make(map[string]*scalarRegister),
		sets:         make(map[string]*orSet),
		dependencies: make(map[string]*dependencyRegister),
		streams:      make(appendStreams),
		comments:     make(map[string]*commentState),
	}, nil
}

// Apply validates, authorizes, and causally folds one already signature-verified
// kind-1900 event.
func (m *TaskMaterializer) Apply(event *gonostr.Event, authority AuthorizationDecision) ApplyResult {
	if m == nil {
		rejection := reject(CodeInvalidEvent, false, "materializer is nil")
		return ApplyResult{Status: StatusRejected, Frontier: []string{}, Rejection: &rejection}
	}
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil {
		rejection := reject(CodeInvalidEvent, false, "%v", err)
		return m.rejectedResult(eventID(event), rejection, nil)
	}
	eventID := event.ID.Hex()
	if eventID == strings.Repeat("0", 64) || event.PubKey.Hex() == strings.Repeat("0", 64) {
		rejection := reject(CodeInvalidEvent, false, "verified event ID and signer are required")
		return m.rejectedResult(eventID, rejection, nil)
	}
	if operation.Domain != protocol.DomainTask && operation.Domain != protocol.DomainComment && operation.Domain != protocol.DomainGate {
		rejection := reject(CodeWrongMaterializerScope, false, "domain %q does not materialize task state", operation.Domain)
		return m.rejectedResult(eventID, rejection, nil)
	}
	if operation.Repository != m.coordinate.Repository || operation.TaskID != m.coordinate.TaskID {
		rejection := reject(CodeCoordinateMismatch, false, "operation targets %s/%s, materializer owns %s/%s",
			operation.Repository, operation.TaskID, m.coordinate.Repository, m.coordinate.TaskID)
		return m.rejectedResult(eventID, rejection, nil)
	}
	fingerprint, err := eventFingerprint(event)
	if err != nil {
		rejection := reject(CodeInvalidEvent, false, "fingerprint event: %v", err)
		return m.rejectedResult(eventID, rejection, nil)
	}
	if node := m.nodes[eventID]; node != nil {
		if node.fingerprint != fingerprint {
			rejection := reject(CodeEventIDCollision, false, "event ID %s was reused with different event bytes", eventID)
			return m.rejectedResult(eventID, rejection, nil)
		}
		return ApplyResult{Status: StatusApplied, EventID: eventID, Duplicate: true, Frontier: m.Frontier()}
	}
	if pending := m.pending[eventID]; pending != nil {
		if pending.fingerprint != fingerprint {
			rejection := reject(CodeEventIDCollision, false, "event ID %s was reused with different event bytes", eventID)
			return m.rejectedResult(eventID, rejection, nil)
		}
		return ApplyResult{
			Status: StatusPendingParent, EventID: eventID, Duplicate: true,
			MissingParents: m.missingReferences(pending.context.Operation), Frontier: m.Frontier(),
		}
	}
	if previous, exists := m.rejected[eventID]; exists {
		if previous.fingerprint != "" && previous.fingerprint != fingerprint {
			rejection := reject(CodeEventIDCollision, false, "event ID %s was reused with different event bytes", eventID)
			return m.rejectedResult(eventID, rejection, nil)
		}
		rejection := previous.rejection
		return m.rejectedResult(eventID, rejection, nil)
	}

	context := OperationContext{
		EventID: eventID, Signer: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt), Operation: cloneOperation(*operation),
	}
	if rejection := validateAuthorization(operation, authority); rejection != nil {
		if rejection.Retryable {
			return m.rejectedResult(eventID, *rejection, nil)
		}
		return m.rejectTerminal(context, fingerprint, *rejection)
	}
	if parentID, rejected := m.rejectedReference(*operation); rejected {
		rejection := reject(CodeParentRejected, false, "parent %s was rejected", parentID)
		return m.rejectTerminal(context, fingerprint, rejection)
	}
	if m.wouldCreatePendingCycle(eventID, operation.Parents) {
		rejection := reject(CodeInvalidCausalReference, false, "operation parents form a cycle")
		return m.rejectTerminal(context, fingerprint, rejection)
	}
	if rejection := m.validateSeedProvenance(*operation); rejection != nil {
		return m.rejectTerminal(context, fingerprint, *rejection)
	}
	missing := m.missingReferences(*operation)
	if len(missing) != 0 {
		m.pending[eventID] = &pendingRecord{
			event: cloneEvent(event), context: cloneContext(context),
			authority: cloneAuthorization(authority), fingerprint: fingerprint,
		}
		return ApplyResult{
			Status: StatusPendingParent, EventID: eventID,
			MissingParents: sortedCopy(missing), Frontier: m.Frontier(),
		}
	}

	if rejection := m.applyPrepared(context, fingerprint, authority, false); rejection != nil {
		return m.rejectTerminal(context, fingerprint, *rejection)
	}
	cascade := m.releasePending()
	return ApplyResult{
		Status: StatusApplied, EventID: eventID, Frontier: m.Frontier(),
		Cascade: cascade,
	}
}

func (m *TaskMaterializer) applyPrepared(context OperationContext, fingerprint string, authority AuthorizationDecision, trustedReplay bool) *Rejection {
	node := m.newNode(context, fingerprint, authority, trustedReplay)
	if rejection := m.validateSeedCoverage(node); rejection != nil {
		return rejection
	}
	state := reducerState{
		registers:    cloneRegisters(m.registers),
		sets:         cloneORSets(m.sets),
		dependencies: cloneDependencies(m.dependencies),
		streams:      cloneStreams(m.streams),
		comments:     cloneComments(m.comments),
	}
	if rejection := m.reduceOperation(node, &state); rejection != nil {
		return rejection
	}

	m.registers = state.registers
	m.sets = state.sets
	m.dependencies = state.dependencies
	m.streams = state.streams
	m.comments = state.comments
	m.nodes[context.EventID] = node
	m.updateFrontier(node)
	return nil
}

func (m *TaskMaterializer) rejectTerminal(context OperationContext, fingerprint string, rejection Rejection) ApplyResult {
	m.rejected[context.EventID] = rejectedRecord{fingerprint: fingerprint, rejection: rejection}
	return m.rejectedResult(context.EventID, rejection, m.releasePending())
}

func (m *TaskMaterializer) rejectedResult(eventID string, rejection Rejection, cascade []CascadeResult) ApplyResult {
	copy := rejection
	return ApplyResult{
		Status: StatusRejected, EventID: eventID, Frontier: m.Frontier(),
		Cascade: append([]CascadeResult(nil), cascade...), Rejection: &copy,
	}
}

func (m *TaskMaterializer) releasePending() []CascadeResult {
	var cascade []CascadeResult
	for {
		progress := false

		var parentRejected []*pendingRecord
		for _, pending := range m.pending {
			if _, rejected := m.rejectedReference(pending.context.Operation); rejected {
				parentRejected = append(parentRejected, pending)
			}
		}
		sortPending(parentRejected)
		for _, pending := range parentRejected {
			if m.pending[pending.context.EventID] == nil {
				continue
			}
			parentID, _ := m.rejectedReference(pending.context.Operation)
			rejection := reject(CodeParentRejected, false, "parent %s was rejected", parentID)
			delete(m.pending, pending.context.EventID)
			m.rejected[pending.context.EventID] = rejectedRecord{fingerprint: pending.fingerprint, rejection: rejection}
			cascade = append(cascade, CascadeResult{Status: StatusRejected, EventID: pending.context.EventID, Rejection: cloneRejection(&rejection)})
			progress = true
		}

		var ready []*pendingRecord
		for _, pending := range m.pending {
			if len(m.missingReferences(pending.context.Operation)) == 0 {
				ready = append(ready, pending)
			}
		}
		sortPending(ready)
		for _, pending := range ready {
			if m.pending[pending.context.EventID] == nil {
				continue
			}
			delete(m.pending, pending.context.EventID)
			if rejection := m.applyPrepared(pending.context, pending.fingerprint, pending.authority, false); rejection != nil {
				m.rejected[pending.context.EventID] = rejectedRecord{fingerprint: pending.fingerprint, rejection: *rejection}
				cascade = append(cascade, CascadeResult{Status: StatusRejected, EventID: pending.context.EventID, Rejection: cloneRejection(rejection)})
			} else {
				cascade = append(cascade, CascadeResult{Status: StatusApplied, EventID: pending.context.EventID})
			}
			progress = true
		}
		if !progress {
			break
		}
	}
	return cascade
}

func (m *TaskMaterializer) policyReference() (string, string) {
	var selected *operationNode
	for _, eventID := range m.frontier {
		node := m.nodes[eventID]
		if node == nil {
			continue
		}
		if selected == nil || compareVersion(versionRef(node.context), versionRef(selected.context)) > 0 {
			selected = node
		}
	}
	if selected == nil {
		return m.basePolicy, m.basePolicyID
	}
	return selected.context.Operation.Policy, selected.context.Operation.PolicyEventID
}

func versionRef(context OperationContext) VersionRef {
	return VersionRef{EventID: context.EventID, Signer: context.Signer, CreatedAt: context.CreatedAt, Operation: context.Operation.Op}
}

// Conflicts returns unresolved scalar conflicts in canonical order.
func (m *TaskMaterializer) Conflicts() []Conflict {
	if m == nil {
		return nil
	}
	conflicts := make([]Conflict, 0, len(m.baseConflicts))
	for _, inherited := range m.baseConflicts {
		conflicts = append(conflicts, Conflict{
			Kind: ConflictScalar, Field: inherited.Field,
			Winner: VersionRef{EventID: inherited.WinnerEventID}, Loser: VersionRef{EventID: inherited.LoserEventID},
			WinnerValue: cloneRaw(inherited.WinnerValue), LoserValue: cloneRaw(inherited.LoserValue),
		})
	}
	conflicts = append(conflicts, scalarConflicts(m.registers)...)
	conflicts = append(conflicts, setConflicts(m.sets, m.nodes)...)
	conflicts = append(conflicts, dependencyConflicts(m.dependencies, m.nodes)...)
	sortConflicts(conflicts)
	return cloneConflicts(conflicts)
}

// Pending returns quarantined operations ordered by (created_at,event_id).
func (m *TaskMaterializer) Pending() []PendingOperation {
	if m == nil || len(m.pending) == 0 {
		return nil
	}
	records := make([]*pendingRecord, 0, len(m.pending))
	for _, record := range m.pending {
		records = append(records, record)
	}
	sortPending(records)
	output := make([]PendingOperation, len(records))
	for i, record := range records {
		output[i] = PendingOperation{
			Context:        cloneContext(record.context),
			Parents:        append([]string(nil), record.context.Operation.Parents...),
			MissingParents: sortedCopy(m.missingReferences(record.context.Operation)),
		}
	}
	return output
}

// Frontier returns the sorted set of maximal applied operation IDs.
func (m *TaskMaterializer) Frontier() []string {
	if m == nil {
		return []string{}
	}
	return append([]string{}, m.frontier...)
}

// StateInfo returns completeness and event counts.
func (m *TaskMaterializer) StateInfo() StateInfo {
	if m == nil {
		return StateInfo{Completeness: CompletenessBoundedIncomplete}
	}
	completeness := CompletenessComplete
	if m.boundedRestore {
		completeness = CompletenessBoundedIncomplete
	} else if len(m.pending) != 0 {
		completeness = CompletenessPendingParents
	}
	return StateInfo{
		Completeness: completeness, AppliedCount: len(m.nodes),
		PendingCount: len(m.pending), RejectedCount: len(m.rejected),
	}
}

func validateAuthorization(operation *protocol.Operation, decision AuthorizationDecision) *Rejection {
	if decision.Outcome == AuthorizationUnresolved || (decision.Outcome != AuthorizationAllow && decision.Outcome != AuthorizationDeny) {
		rejection := reject(CodeAuthorizationUnresolved, true, "authorization decision is unresolved")
		return &rejection
	}
	if decision.Outcome == AuthorizationDeny {
		message := "authorization denied"
		if decision.Reason != "" {
			message = fmt.Sprintf("authorization denied: %s", decision.Reason)
		}
		rejection := reject(CodeAuthorizationDenied, false, "%s", message)
		return &rejection
	}
	capabilities := make(map[AuthorityCapability]struct{}, len(decision.Capabilities))
	var previous AuthorityCapability
	for i, capability := range decision.Capabilities {
		if !validCapability(capability) || (i > 0 && capability <= previous) {
			rejection := reject(CodeAuthorizationUnresolved, true, "capabilities must be sorted, unique, and recognized")
			return &rejection
		}
		capabilities[capability] = struct{}{}
		previous = capability
	}
	required := []AuthorityCapability{CapabilityMutation}
	switch operation.Op {
	case protocol.OpFieldSet, protocol.OpFieldClear:
		if operation.Field == "metadata/"+protocol.DisplayAliasMetadataKey {
			required = append(required, CapabilityCoordination)
		}
	case protocol.OpClaimGrant:
		required = append(required, CapabilityCoordination)
	case protocol.OpDeletePurgeMarker:
		required = append(required, CapabilityCoordination, CapabilityPurge)
	case protocol.OpReviewApprove, protocol.OpReviewReject:
		required = append(required, CapabilityReview)
	case protocol.OpGateRespond, protocol.OpQualityRespond:
		// Answering a gate is an authority decision, exactly as approving a
		// review is. Requiring one is not: a requirement only says that
		// something must be answered before the task can close.
		required = append(required, CapabilityGate)
	case protocol.OpLifecycleTransition:
		protected := decision.ProtectedTransition
		var payload LifecycleTransitionPayload
		if decodePayload(operation.Value, &payload) == nil {
			if action, err := normalizeLifecycleAction(payload); err == nil && protectedLifecycleAction(action) {
				protected = true
			}
		}
		if protected {
			required = append(required, CapabilityProtectedTransition)
		}
	}
	for _, capability := range required {
		if _, ok := capabilities[capability]; !ok {
			rejection := reject(CodeAuthorityMissing, false, "operation %q requires capability %q", operation.Op, capability)
			return &rejection
		}
	}
	return nil
}

func validCapability(capability AuthorityCapability) bool {
	switch capability {
	case CapabilityMutation, CapabilityCoordination, CapabilityProtectedTransition,
		CapabilityReview, CapabilityGate, CapabilityPurge, CapabilityCommentModeration:
		return true
	default:
		return false
	}
}

func cloneAuthorization(input AuthorizationDecision) AuthorizationDecision {
	input.Capabilities = append([]AuthorityCapability(nil), input.Capabilities...)
	return input
}

func eventID(event *gonostr.Event) string {
	if event == nil {
		return ""
	}
	return event.ID.Hex()
}
