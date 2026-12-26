package materializer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const purgedStatus = "purged"

type lifecycleState struct {
	status         string
	statusCategory protocol.StatusCategory
	deferUntil     *int64
	archivedAt     *int64
	deletedAt      *int64
	recoverUntil   *int64
	duplicateOf    string
	supersededBy   string
	purged         bool
}

type registerEffect struct {
	field string
	value json.RawMessage
	clear bool
}

type causalWrite struct {
	effect registerEffect
	node   *operationNode
}

func normalizeLifecycleAction(payload LifecycleTransitionPayload) (LifecycleAction, error) {
	action := payload.Action
	if action == "" {
		action = LifecycleActionTransition
	}
	switch action {
	case LifecycleActionTransition, LifecycleActionDefer, LifecycleActionUndefer,
		LifecycleActionReopen, LifecycleActionArchive, LifecycleActionUnarchive,
		LifecycleActionDuplicateMerge, LifecycleActionSupersede:
		return action, nil
	default:
		return "", fmt.Errorf("unknown lifecycle action %q", action)
	}
}

func protectedLifecycleAction(action LifecycleAction) bool {
	switch action {
	case LifecycleActionReopen, LifecycleActionArchive, LifecycleActionUnarchive,
		LifecycleActionDuplicateMerge, LifecycleActionSupersede:
		return true
	default:
		return false
	}
}

func validateLifecycleTransition(current lifecycleState, payload LifecycleTransitionPayload, createdAt int64) error {
	action, err := normalizeLifecycleAction(payload)
	if err != nil {
		return err
	}
	if current.purged {
		return fmt.Errorf("purged task is terminal")
	}

	requireDestination := func() error {
		if strings.TrimSpace(payload.Status) == "" || !payload.StatusCategory.Valid() {
			return fmt.Errorf("status and valid status_category are required")
		}
		return nil
	}
	forbidDestination := func() error {
		if payload.Status != "" || payload.StatusCategory != "" || payload.WorkflowStateID != "" {
			return fmt.Errorf("status, status_category, and workflow_state_id are not valid for %s", action)
		}
		return nil
	}
	forbidAuxiliary := func(allowDefer, allowRelated bool) error {
		if !allowDefer && payload.DeferUntil != nil {
			return fmt.Errorf("defer_until is not valid for %s", action)
		}
		if !allowRelated && payload.RelatedTaskID != "" {
			return fmt.Errorf("related_task_id is not valid for %s", action)
		}
		return nil
	}

	switch action {
	case LifecycleActionTransition:
		if err := requireDestination(); err != nil {
			return err
		}
		if err := forbidAuxiliary(false, false); err != nil {
			return err
		}
		if isReservedTerminalStatus(current.status) {
			return fmt.Errorf("reserved terminal status %q cannot transition", current.status)
		}
	case LifecycleActionDefer:
		if err := requireDestination(); err != nil {
			return err
		}
		if payload.Status != "deferred" || payload.StatusCategory != protocol.StatusBacklog {
			return fmt.Errorf("defer requires status deferred and status_category backlog")
		}
		if payload.DeferUntil == nil || *payload.DeferUntil <= createdAt {
			return fmt.Errorf("defer_until must be after the operation timestamp")
		}
		if current.statusCategory == protocol.StatusCompleted || current.statusCategory == protocol.StatusCanceled || isReservedTerminalStatus(current.status) {
			return fmt.Errorf("terminal task cannot be deferred")
		}
		if err := forbidAuxiliary(true, false); err != nil {
			return err
		}
	case LifecycleActionUndefer:
		if err := requireDestination(); err != nil {
			return err
		}
		if current.status != "deferred" {
			return fmt.Errorf("undefer requires a causally current deferred state")
		}
		if !nonTerminalDestination(payload.Status, payload.StatusCategory) || payload.Status == "deferred" {
			return fmt.Errorf("undefer destination must be a non-terminal, non-deferred state")
		}
		if err := forbidAuxiliary(false, false); err != nil {
			return err
		}
	case LifecycleActionReopen:
		if err := requireDestination(); err != nil {
			return err
		}
		if current.statusCategory != protocol.StatusCompleted && current.statusCategory != protocol.StatusCanceled {
			return fmt.Errorf("reopen requires a causally current completed or canceled state")
		}
		if isReservedTerminalStatus(current.status) {
			return fmt.Errorf("reserved terminal status %q cannot be reopened", current.status)
		}
		if !nonTerminalDestination(payload.Status, payload.StatusCategory) || payload.Status == "deferred" {
			return fmt.Errorf("reopen destination must be a non-terminal, non-deferred state")
		}
		if err := forbidAuxiliary(false, false); err != nil {
			return err
		}
	case LifecycleActionArchive:
		if err := forbidDestination(); err != nil {
			return err
		}
		if err := forbidAuxiliary(false, false); err != nil {
			return err
		}
		if current.archivedAt != nil {
			return fmt.Errorf("task is already archived")
		}
	case LifecycleActionUnarchive:
		if err := forbidDestination(); err != nil {
			return err
		}
		if err := forbidAuxiliary(false, false); err != nil {
			return err
		}
		if current.archivedAt == nil {
			return fmt.Errorf("task is not archived")
		}
	case LifecycleActionDuplicateMerge:
		if err := requireDestination(); err != nil {
			return err
		}
		if payload.Status != "duplicate" || payload.StatusCategory != protocol.StatusCanceled || !validIdentifier(payload.RelatedTaskID) {
			return fmt.Errorf("duplicate-merge requires duplicate/canceled and related_task_id")
		}
		if current.duplicateOf != "" && current.duplicateOf != payload.RelatedTaskID {
			return fmt.Errorf("task is already linked to a different duplicate target")
		}
		if err := forbidAuxiliary(false, true); err != nil {
			return err
		}
	case LifecycleActionSupersede:
		if err := requireDestination(); err != nil {
			return err
		}
		if payload.Status != "superseded" || payload.StatusCategory != protocol.StatusCanceled || !validIdentifier(payload.RelatedTaskID) {
			return fmt.Errorf("supersede requires superseded/canceled and related_task_id")
		}
		if current.supersededBy != "" && current.supersededBy != payload.RelatedTaskID {
			return fmt.Errorf("task is already linked to a different superseding target")
		}
		if err := forbidAuxiliary(false, true); err != nil {
			return err
		}
	}
	return nil
}

func nonTerminalDestination(status string, category protocol.StatusCategory) bool {
	return strings.TrimSpace(status) != "" && category.Valid() &&
		category != protocol.StatusCompleted && category != protocol.StatusCanceled &&
		!isReservedTerminalStatus(status)
}

func isReservedTerminalStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "duplicate", "superseded", purgedStatus:
		return true
	default:
		return false
	}
}

func lifecycleEffects(node *operationNode, payload LifecycleTransitionPayload, action LifecycleAction) []registerEffect {
	createdAt := node.context.CreatedAt
	switch action {
	case LifecycleActionArchive:
		return []registerEffect{jsonEffect("archived_at", createdAt)}
	case LifecycleActionUnarchive:
		return []registerEffect{clearEffect("archived_at")}
	}

	effects := transitionEffects(payload, createdAt)
	switch action {
	case LifecycleActionDefer:
		effects = append(effects, jsonEffect("defer_until", *payload.DeferUntil))
	case LifecycleActionUndefer:
		effects = append(effects, clearEffect("defer_until"))
	case LifecycleActionReopen:
		effects = append(effects, clearEffect("defer_until"), clearEffect("closed_at"), clearEffect("close_reason"))
	case LifecycleActionDuplicateMerge:
		effects = append(effects, jsonEffect("duplicate_of", payload.RelatedTaskID))
	case LifecycleActionSupersede:
		effects = append(effects, jsonEffect("superseded_by", payload.RelatedTaskID))
	}
	for _, asserted := range []struct {
		field string
		value *int64
	}{
		{"started_at", payload.AssertedStartedAt},
		{"claimed_at", payload.AssertedClaimedAt},
		{"blocked_at", payload.AssertedBlockedAt},
		{"reviewed_at", payload.AssertedReviewedAt},
		{"closed_at", payload.AssertedClosedAt},
	} {
		if asserted.value != nil {
			effects = append(effects, jsonEffect(asserted.field, *asserted.value))
		}
	}
	return effects
}

func lifecycleAssertionsPresent(payload LifecycleTransitionPayload) bool {
	return payload.AssertedStartedAt != nil || payload.AssertedClaimedAt != nil ||
		payload.AssertedBlockedAt != nil || payload.AssertedReviewedAt != nil || payload.AssertedClosedAt != nil
}

func validateLifecycleAssertions(payload LifecycleTransitionPayload) error {
	for _, value := range []*int64{payload.AssertedStartedAt, payload.AssertedClaimedAt, payload.AssertedBlockedAt, payload.AssertedReviewedAt, payload.AssertedClosedAt} {
		if value != nil && *value <= 0 {
			return fmt.Errorf("asserted lifecycle timestamps require positive Unix seconds")
		}
	}
	return nil
}

func transitionEffects(payload LifecycleTransitionPayload, createdAt int64) []registerEffect {
	effects := []registerEffect{
		jsonEffect("status", payload.Status),
		jsonEffect("status_category", payload.StatusCategory),
		jsonEffect("workflow_state_id", payload.WorkflowStateID),
		jsonEffect("status_reason", payload.Reason),
	}
	switch payload.StatusCategory {
	case protocol.StatusStarted:
		effects = append(effects, jsonEffect("started_at", createdAt))
	case protocol.StatusCompleted, protocol.StatusCanceled:
		closeReason := payload.CloseReason
		if closeReason == "" {
			closeReason = payload.Reason
		}
		effects = append(effects, jsonEffect("closed_at", createdAt), jsonEffect("close_reason", closeReason))
	default:
		effects = append(effects, clearEffect("closed_at"), clearEffect("close_reason"))
	}
	if strings.EqualFold(payload.Status, "blocked") {
		effects = append(effects, jsonEffect("blocked_at", createdAt))
	}
	return effects
}

func purgeEffects(node *operationNode) []registerEffect {
	return transitionEffects(LifecycleTransitionPayload{
		Status: purgedStatus, StatusCategory: protocol.StatusCanceled, Reason: purgedStatus,
	}, node.context.CreatedAt)
}

func jsonEffect(field string, value any) registerEffect {
	raw, _ := json.Marshal(value)
	return registerEffect{field: field, value: raw}
}

func clearEffect(field string) registerEffect {
	return registerEffect{field: field, value: json.RawMessage("null"), clear: true}
}

func applyRegisterEffects(registers map[string]*scalarRegister, node *operationNode, effects []registerEffect) {
	for _, effect := range effects {
		addRegisterVersion(registers, effect.field, node, effect.value, effect.clear)
	}
}

func (m *TaskMaterializer) causalLifecycleState(node *operationNode) (lifecycleState, error) {
	var task protocol.TaskStateV3
	if m.baseTask != nil {
		cloned, err := cloneTaskState(*m.baseTask)
		if err != nil {
			return lifecycleState{}, err
		}
		task = cloned
	}

	writes := make(map[string][]causalWrite)
	ancestorIDs := make([]string, 0, len(node.ancestors))
	for eventID := range node.ancestors {
		ancestorIDs = append(ancestorIDs, eventID)
	}
	sort.Strings(ancestorIDs)
	purged := strings.EqualFold(task.Status, purgedStatus)
	for _, eventID := range ancestorIDs {
		ancestor := m.nodes[eventID]
		if ancestor == nil {
			continue
		}
		effects, err := lifecycleHistoryEffects(ancestor)
		if err != nil {
			return lifecycleState{}, err
		}
		for _, effect := range effects {
			writes[effect.field] = append(writes[effect.field], causalWrite{effect: effect, node: ancestor})
		}
		if ancestor.context.Operation.Op == protocol.OpDeletePurgeMarker {
			purged = true
		}
	}

	fields := make([]string, 0, len(writes))
	for field := range writes {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		winner := causalWriteWinner(writes[field])
		if err := applyRegisterValue(&task, field, winner.effect.value, winner.effect.clear); err != nil {
			return lifecycleState{}, err
		}
	}
	return lifecycleState{
		status: task.Status, statusCategory: task.StatusCategory,
		deferUntil: cloneInt64(task.DeferUntil), archivedAt: cloneInt64(task.ArchivedAt),
		deletedAt: cloneInt64(task.DeletedAt), recoverUntil: cloneInt64(task.RecoverUntil),
		duplicateOf: task.DuplicateOf, supersededBy: task.SupersededBy, purged: purged,
	}, nil
}

func lifecycleHistoryEffects(node *operationNode) ([]registerEffect, error) {
	operation := node.context.Operation
	switch operation.Op {
	case protocol.OpLifecycleTransition:
		var payload LifecycleTransitionPayload
		if err := decodePayload(operation.Value, &payload); err != nil {
			return nil, err
		}
		action, err := normalizeLifecycleAction(payload)
		if err != nil {
			return nil, err
		}
		return lifecycleEffects(node, payload, action), nil
	case protocol.OpDeleteSoft:
		var payload DeleteSoftPayload
		if err := decodePayload(operation.Value, &payload); err != nil {
			return nil, err
		}
		effects := []registerEffect{jsonEffect("deleted_at", node.context.CreatedAt)}
		if payload.RecoverUntil != nil {
			effects = append(effects, jsonEffect("recover_until", *payload.RecoverUntil))
		} else {
			effects = append(effects, clearEffect("recover_until"))
		}
		return effects, nil
	case protocol.OpDeleteRestore:
		return []registerEffect{clearEffect("deleted_at"), clearEffect("recover_until")}, nil
	case protocol.OpDeletePurgeMarker:
		return purgeEffects(node), nil
	case protocol.OpFieldSet, protocol.OpFieldClear:
		if !lifecycleScalarField(operation.Field) {
			return nil, nil
		}
		value, clear, rejection := normalizeScalar(operation.Field, operation.Value, operation.Op == protocol.OpFieldClear)
		if rejection.Code != "" {
			return nil, fmt.Errorf("invalid applied lifecycle scalar %s", operation.Field)
		}
		return []registerEffect{{field: operation.Field, value: value, clear: clear}}, nil
	default:
		return nil, nil
	}
}

func lifecycleScalarField(field string) bool {
	switch field {
	case "defer_until", "archived_at", "recover_until", "duplicate_of", "superseded_by":
		return true
	default:
		return false
	}
}

func causalWriteWinner(writes []causalWrite) causalWrite {
	candidates := make([]causalWrite, 0, len(writes))
	for i, candidate := range writes {
		dominated := false
		for j, other := range writes {
			if i == j {
				continue
			}
			if _, causal := other.node.ancestors[candidate.node.context.EventID]; causal {
				dominated = true
				break
			}
		}
		if !dominated {
			candidates = append(candidates, candidate)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return compareVersion(versionRef(candidates[i].node.context), versionRef(candidates[j].node.context)) > 0
	})
	return candidates[0]
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func isPurgedTask(task protocol.TaskStateV3) bool {
	return strings.EqualFold(strings.TrimSpace(task.Status), purgedStatus)
}

func redactPurgedTask(task protocol.TaskStateV3) protocol.TaskStateV3 {
	return protocol.TaskStateV3{
		ID: task.ID, Title: "[purged]", Repository: task.Repository,
		Status: purgedStatus, StatusCategory: protocol.StatusCanceled,
		ClosedAt: cloneInt64(task.ClosedAt), CloseReason: purgedStatus,
		DeletedAt: cloneInt64(task.DeletedAt), RecoverUntil: cloneInt64(task.RecoverUntil),
		Evidence: task.Evidence, Patches: task.Patches, PurgedAt: cloneInt64(task.ClosedAt),
	}
}
