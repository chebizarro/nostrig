package taskfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type duplicateTaskStateReader interface {
	DuplicateTaskState(context.Context, string, string) (protocol.TaskStateV3, bool, error)
}

func preflightDuplicateTarget(ctx context.Context, ledger Ledger, repository, sourceTaskID, targetTaskID string) error {
	repository = strings.TrimSpace(repository)
	sourceTaskID = strings.TrimPrefix(strings.TrimSpace(sourceTaskID), "task:")
	targetTaskID = strings.TrimPrefix(strings.TrimSpace(targetTaskID), "task:")
	if sourceTaskID == targetTaskID {
		return &ConflictError{Resource: "task", Reason: "duplicate_self_link", Status: targetTaskID}
	}
	target, err := ledger.GetTask(ctx, targetTaskID)
	if err != nil {
		return err
	}
	if target == nil {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_not_found", Status: targetTaskID}
	}
	if targetRepository := taskRepository(target); targetRepository == "" || targetRepository != repository {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_repository_mismatch", Status: targetRepository}
	}
	reader, ok := ledger.(duplicateTaskStateReader)
	if !ok {
		return fmt.Errorf("handler ledger does not support duplicate task state reads")
	}
	state, found, err := reader.DuplicateTaskState(ctx, repository, targetTaskID)
	if err != nil {
		return err
	}
	if !found {
		// A legacy-only target cannot contain a V3 duplicate link or purge marker.
		return nil
	}
	if state.ID != targetTaskID {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_not_found", Status: targetTaskID}
	}
	if state.Repository != "" && state.Repository != repository {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_repository_mismatch", Status: state.Repository}
	}
	if state.DeletedAt != nil || strings.EqualFold(strings.TrimSpace(state.Status), "purged") {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_deleted", Status: state.Status}
	}
	if canonicalTarget := strings.TrimPrefix(strings.TrimSpace(state.DuplicateOf), "task:"); canonicalTarget != "" {
		return &ConflictError{Resource: "task", Reason: "duplicate_target_not_canonical", Status: canonicalTarget}
	}
	return nil
}

func decodeParamObject(raw json.RawMessage) (map[string]any, error) {
	params := map[string]any{}
	if len(raw) == 0 {
		return params, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&params); err != nil {
		return nil, err
	}
	if params == nil {
		return map[string]any{}, nil
	}
	return params, nil
}

var richClearableFields = map[string]protocol.TaskMutationField{
	"estimate_points": protocol.TaskFieldEstimatePoints,
	"due_at":          protocol.TaskFieldDueAt,
	"expires_at":      protocol.TaskFieldExpiresAt,
	"design":          protocol.TaskFieldDesign,
}

func richTaskUpdateDelta(params map[string]any) (*TaskProtocolDelta, error) {
	delta := &TaskProtocolDelta{}
	setFields := map[protocol.TaskMutationField]bool{}
	for _, item := range []struct {
		name  string
		field protocol.TaskMutationField
		kind  string
	}{
		{"estimate_points", protocol.TaskFieldEstimatePoints, "estimate"},
		{"due_at", protocol.TaskFieldDueAt, "date"},
		{"expires_at", protocol.TaskFieldExpiresAt, "date"},
		{"design", protocol.TaskFieldDesign, "string"},
	} {
		value, present := params[item.name]
		if !present {
			continue
		}
		var raw json.RawMessage
		var err error
		switch item.kind {
		case "estimate":
			raw, err = richEstimateValue(value)
		case "date":
			raw, err = richDateValue(item.name, value)
		case "string":
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				err = fmt.Errorf("%s must be a non-empty string; use clear_fields to clear it", item.name)
			} else {
				raw, _ = json.Marshal(text)
			}
		}
		if err != nil {
			return nil, err
		}
		delta.Scalars = append(delta.Scalars, protocol.TaskScalarMutation{Field: item.field, Action: protocol.TaskScalarSet, Value: raw})
		setFields[item.field] = true
	}

	if _, present := params["clear_fields"]; present {
		fields, err := strictStringList(params, "clear_fields")
		if err != nil {
			return nil, err
		}
		if len(fields) == 0 {
			return nil, fmt.Errorf("clear_fields must not be empty")
		}
		for _, name := range fields {
			field, allowed := richClearableFields[name]
			if !allowed {
				return nil, fmt.Errorf("field %q cannot be cleared", name)
			}
			if setFields[field] {
				return nil, fmt.Errorf("field %q cannot be set and cleared together", name)
			}
			delta.Scalars = append(delta.Scalars, protocol.TaskScalarMutation{Field: field, Action: protocol.TaskScalarClear})
		}
	}

	for _, item := range []struct {
		field                  protocol.TaskMutationField
		setKey, addKey, remKey string
	}{
		{protocol.TaskFieldSkills, "set_skills", "add_skills", "remove_skills"},
		{protocol.TaskFieldSpecIDs, "set_spec_ids", "add_spec_ids", "remove_spec_ids"},
		{protocol.TaskFieldLabelIDs, "set_label_ids", "add_label_ids", "remove_label_ids"},
		// The intake back-link is an ordinary string set, so accepting a
		// request records the link the same way every other membership is
		// recorded: as a signed statement on the task, not as a row a
		// projection keeps about it.
		{protocol.TaskFieldIntakeRequestRefs, "set_intake_refs", "add_intake_refs", "remove_intake_refs"},
	} {
		_, hasSet := params[item.setKey]
		_, hasAdd := params[item.addKey]
		_, hasRemove := params[item.remKey]
		if hasSet && (hasAdd || hasRemove) {
			return nil, fmt.Errorf("%s cannot be combined with %s or %s", item.setKey, item.addKey, item.remKey)
		}
		mutation := protocol.TaskStringSetMutation{Field: item.field}
		if hasSet {
			values, err := strictStringList(params, item.setKey)
			if err != nil {
				return nil, err
			}
			mutation.Set = &values
		}
		if hasAdd {
			values, err := strictStringList(params, item.addKey)
			if err != nil {
				return nil, err
			}
			mutation.Adds = values
		}
		if hasRemove {
			values, err := strictStringList(params, item.remKey)
			if err != nil {
				return nil, err
			}
			mutation.Removes = values
		}
		if mutation.Set != nil || len(mutation.Adds) != 0 || len(mutation.Removes) != 0 {
			delta.Sets = append(delta.Sets, mutation)
		}
	}
	if raw, present := params["workflow_state_id"]; present {
		state, ok := raw.(string)
		if !ok || strings.TrimSpace(state) == "" {
			return nil, fmt.Errorf("workflow_state_id must be a non-empty configured state identifier")
		}
		if _, statusPresent := params["status"]; statusPresent {
			// A state names its own status and category. Accepting both would
			// let a caller assert a status the configured state does not have.
			return nil, fmt.Errorf("workflow_state_id and status cannot be combined")
		}
		// Only the state travels. The coordinator fills the canonical status and
		// category from the pinned configuration, so neither can be spoofed.
		delta.Lifecycle = &TaskLifecycleMutation{
			Action: materializer.LifecycleActionTransition, WorkflowStateID: strings.TrimSpace(state),
		}
	}
	return normalizeTaskProtocolDelta(delta)
}

func richLifecycleDelta(method string, params map[string]any, now time.Time) (*TaskProtocolDelta, error) {
	reason, err := optionalStrictString(params, "reason")
	if err != nil {
		return nil, err
	}
	delta := &TaskProtocolDelta{}
	switch method {
	case "task/defer":
		until, err := requiredRichDate(params, "defer_until")
		if err != nil {
			return nil, err
		}
		if until <= now.Unix() {
			return nil, fmt.Errorf("defer_until must be after the mutation timestamp")
		}
		delta.Lifecycle = &TaskLifecycleMutation{Action: materializer.LifecycleActionDefer, Status: "deferred", StatusCategory: protocol.StatusBacklog, Reason: reason, DeferUntil: &until}
	case "task/undefer", "task/reopen":
		status := "open"
		if method == "task/undefer" {
			status, err = requiredStrictString(params, "status")
		} else if _, present := params["status"]; present {
			status, err = requiredStrictString(params, "status")
		}
		if err != nil {
			return nil, err
		}
		canonical, category, err := nonTerminalLifecycleDestination(status)
		if err != nil {
			return nil, err
		}
		action := materializer.LifecycleActionUndefer
		if method == "task/reopen" {
			action = materializer.LifecycleActionReopen
		}
		delta.Lifecycle = &TaskLifecycleMutation{Action: action, Status: canonical, StatusCategory: category, Reason: reason}
	case "task/archive":
		delta.Lifecycle = &TaskLifecycleMutation{Action: materializer.LifecycleActionArchive, Reason: reason}
	case "task/unarchive":
		delta.Lifecycle = &TaskLifecycleMutation{Action: materializer.LifecycleActionUnarchive, Reason: reason}
	case "task/pin", "task/unpin", "task/hook", "task/unhook":
		field := protocol.TaskFieldPinned
		if strings.Contains(method, "hook") {
			field = protocol.TaskFieldHooked
		}
		value := method == "task/pin" || method == "task/hook"
		raw, _ := json.Marshal(value)
		delta.Scalars = []protocol.TaskScalarMutation{{Field: field, Action: protocol.TaskScalarSet, Value: raw}}
	case "task/duplicate", "task/duplicate-merge":
		target, err := canonicalRelatedTaskID(params, "duplicate_of")
		if err != nil {
			return nil, err
		}
		action := TaskLifecycleActionDuplicate
		status := ""
		category := protocol.StatusCategory("")
		if method == "task/duplicate-merge" {
			action = materializer.LifecycleActionDuplicateMerge
			status, category = "duplicate", protocol.StatusCanceled
		}
		delta.Lifecycle = &TaskLifecycleMutation{Action: action, Status: status, StatusCategory: category, Reason: reason, RelatedTaskID: strings.TrimPrefix(target, "task:")}
	case "task/delete":
		var recoverUntil *int64
		if _, present := params["recover_until"]; present {
			value, err := requiredRichDate(params, "recover_until")
			if err != nil {
				return nil, err
			}
			if value <= now.Unix() {
				return nil, fmt.Errorf("recover_until must be after the mutation timestamp")
			}
			recoverUntil = &value
		}
		delta.Delete = &TaskDeleteMutation{Action: TaskDeleteSoft, Reason: reason, RecoverUntil: recoverUntil}
	case "task/restore":
		delta.Delete = &TaskDeleteMutation{Action: TaskDeleteRestore, Reason: reason}
	case "task/purge":
		if strings.TrimSpace(reason) == "" {
			return nil, fmt.Errorf("reason is required")
		}
		delta.Delete = &TaskDeleteMutation{Action: TaskDeletePurge, Reason: reason}
	default:
		return nil, fmt.Errorf("unsupported rich task method %q", method)
	}
	return normalizeTaskProtocolDelta(delta)
}

func richLifecycleV2Status(method string, params map[string]any) (beadspb.Status, bool, error) {
	switch method {
	case "task/defer":
		return beadspb.Status_STATUS_DEFERRED, true, nil
	case "task/undefer", "task/reopen":
		status := "open"
		var err error
		if method == "task/undefer" {
			status, err = requiredStrictString(params, "status")
		} else if _, present := params["status"]; present {
			status, err = requiredStrictString(params, "status")
		}
		if err != nil {
			return 0, false, err
		}
		value, err := parseTaskStatusParam(status)
		return value, err == nil, err
	case "task/duplicate-merge", "task/purge":
		return beadspb.Status_STATUS_CLOSED, true, nil
	default:
		return 0, false, nil
	}
}

func richEstimateValue(value any) (json.RawMessage, error) {
	var number int64
	switch typed := value.(type) {
	case float64:
		if math.Trunc(typed) != typed || typed < 0 || typed > math.MaxInt32 {
			return nil, fmt.Errorf("estimate_points must be a non-negative integer")
		}
		number = int64(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return nil, fmt.Errorf("estimate_points must be a non-negative integer")
		}
		number = parsed
	case int:
		number = int64(typed)
	case int32:
		number = int64(typed)
	case int64:
		number = typed
	default:
		return nil, fmt.Errorf("estimate_points must be a JSON integer")
	}
	if number < 0 || number > math.MaxInt32 {
		return nil, fmt.Errorf("estimate_points must be a non-negative integer")
	}
	return json.RawMessage(strconv.FormatInt(number, 10)), nil
}

func richDateValue(name string, value any) (json.RawMessage, error) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%s must be an RFC3339 string", name)
	}
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(text))
	if err != nil {
		return nil, fmt.Errorf("%s must be an RFC3339 string: %w", name, err)
	}
	return json.RawMessage(strconv.FormatInt(parsed.Unix(), 10)), nil
}

func requiredRichDate(params map[string]any, name string) (int64, error) {
	raw, present := params[name]
	if !present {
		return 0, fmt.Errorf("%s is required", name)
	}
	value, err := richDateValue(name, raw)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(value), 10, 64)
}

func strictStringList(params map[string]any, name string) ([]string, error) {
	raw, present := params[name]
	if !present || raw == nil {
		return nil, nil
	}
	var input []any
	switch typed := raw.(type) {
	case []any:
		input = typed
	case []string:
		input = make([]any, len(typed))
		for index := range typed {
			input[index] = typed[index]
		}
	default:
		input = []any{typed}
	}
	values := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, item := range input {
		value, ok := item.(string)
		if !ok || strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) {
			return nil, fmt.Errorf("%s values must be non-empty canonical strings", name)
		}
		if _, duplicate := seen[value]; duplicate {
			return nil, fmt.Errorf("%s contains duplicate value %q", name, value)
		}
		seen[value] = struct{}{}
		values = append(values, value)
	}
	return values, nil
}

func requiredStrictString(params map[string]any, name string) (string, error) {
	value, present := params[name]
	if !present {
		return "", fmt.Errorf("%s is required", name)
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return strings.TrimSpace(text), nil
}

func canonicalRelatedTaskID(params map[string]any, name string) (string, error) {
	value, present := params[name]
	if !present {
		return "", fmt.Errorf("%s is required", name)
	}
	text, ok := value.(string)
	if !ok || text != strings.TrimSpace(text) {
		return "", fmt.Errorf("%s must be a canonical task ID", name)
	}
	text = strings.TrimPrefix(text, "task:")
	if text == "" || len(text) > 256 || strings.ContainsAny(text, "\x00\r\n") {
		return "", fmt.Errorf("%s must be a canonical task ID", name)
	}
	return text, nil
}

func optionalStrictString(params map[string]any, name string) (string, error) {
	value, present := params[name]
	if !present || value == nil {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return strings.TrimSpace(text), nil
}

func requirePurgeAuthorization(handler *Handler) error {
	if handler == nil || handler.DualWrite == nil || !handler.DualWrite.Enabled {
		return fmt.Errorf("task/purge requires dual-write mutation, purge, and coordination capabilities")
	}
	required := map[materializer.AuthorityCapability]bool{
		materializer.CapabilityMutation: false, materializer.CapabilityPurge: false, materializer.CapabilityCoordination: false,
	}
	for _, capability := range handler.DualWrite.MigrationAuthorization.Capabilities {
		if _, present := required[capability]; present {
			required[capability] = true
		}
	}
	for _, capability := range []materializer.AuthorityCapability{materializer.CapabilityMutation, materializer.CapabilityPurge, materializer.CapabilityCoordination} {
		if !required[capability] {
			return fmt.Errorf("task/purge requires materializer capability %q", capability)
		}
	}
	return nil
}

func nonTerminalLifecycleDestination(value string) (string, protocol.StatusCategory, error) {
	canonical := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "-", "_")
	switch canonical {
	case "open":
		return canonical, protocol.StatusUnstarted, nil
	case "in_progress", "blocked":
		return canonical, protocol.StatusStarted, nil
	default:
		return "", "", fmt.Errorf("status %q is not a non-terminal lifecycle destination", value)
	}
}
