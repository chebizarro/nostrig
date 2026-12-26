package taskfabric

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// PolicyReference pins the policy coordinate and immutable event revision used
// to authorize a deterministic mutation plan.
type PolicyReference struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
}

// TaskMutationIntent is the pure input to CompileTaskMutation. Current is the
// exact frozen-materializer snapshot paired with ReplayBasis; an empty Current
// is used only for a new task or a deterministic legacy seed.
type TaskMutationIntent struct {
	CommandID                string
	Repository               string
	Current                  protocol.TaskStateV3
	ReplayBasis              *materializer.ReplayBasis
	Desired                  *beadspb.Issue
	ProtocolDelta            *TaskProtocolDelta
	Policy                   PolicyReference
	At                       time.Time
	Delete                   bool
	DeleteReason             string
	RecoverUntil             *int64
	Import                   *protocol.ImportMetadata
	DependencyDelta          *dependency.EdgeDelta
	DependencySnapshotToken  string
	DependencyPolicyRevision string
	// Workflow and WorkflowEventID pin the exact configuration revision this
	// mutation was validated against. They are set only where a repository has
	// activated workflow enforcement, so a repository that has not keeps
	// producing byte-identical operations.
	Workflow        string
	WorkflowEventID string
	GrantReference  string
}

// CompileTaskMutation translates a V2 mutation result into the closed V3
// operation vocabulary. It never signs, applies, or publishes events.
func CompileTaskMutation(intent TaskMutationIntent) ([]protocol.Operation, error) {
	if strings.TrimSpace(intent.CommandID) == "" || strings.TrimSpace(intent.Repository) == "" {
		return nil, fmt.Errorf("command ID and repository are required")
	}
	if intent.At.IsZero() {
		return nil, fmt.Errorf("mutation timestamp is required")
	}
	if intent.Desired == nil {
		return nil, fmt.Errorf("desired issue is required")
	}
	if intent.Desired.Id == "" {
		return nil, fmt.Errorf("desired task ID is required")
	}
	if intent.Current.ID != "" && intent.Current.ID != intent.Desired.Id {
		return nil, fmt.Errorf("current and desired task IDs differ")
	}
	if intent.Current.Repository != "" && intent.Current.Repository != intent.Repository {
		return nil, fmt.Errorf("current task repository differs from mutation repository")
	}
	if intent.Desired.Repository != "" && intent.Desired.Repository != intent.Repository {
		return nil, fmt.Errorf("desired task repository differs from mutation repository")
	}
	protocolDelta, err := normalizeTaskProtocolDelta(intent.ProtocolDelta)
	if err != nil {
		return nil, fmt.Errorf("normalize protocol delta: %w", err)
	}
	if intent.Current.ID == "" && strings.TrimSpace(intent.Desired.Epic) != "" && !taskDeltaHasScalar(protocolDelta, protocol.TaskFieldParentID) {
		if protocolDelta == nil {
			protocolDelta = &TaskProtocolDelta{}
		}
		parent, _ := json.Marshal(strings.TrimSpace(intent.Desired.Epic))
		protocolDelta.Scalars = append(protocolDelta.Scalars, protocol.TaskScalarMutation{Field: protocol.TaskFieldParentID, Action: protocol.TaskScalarSet, Value: parent})
		protocolDelta, err = normalizeTaskProtocolDelta(protocolDelta)
		if err != nil {
			return nil, fmt.Errorf("promote legacy epic to parent_id: %w", err)
		}
	}

	base := func(name protocol.OperationName) protocol.Operation {
		domain, _ := name.Domain()
		return protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: domain, Op: name,
			Repository: intent.Repository, TaskID: intent.Desired.Id,
			Policy: intent.Policy.Coordinate, PolicyEventID: intent.Policy.EventID,
			Grant: strings.TrimSpace(intent.GrantReference), Import: cloneImportMetadata(intent.Import),
		}
	}
	var operations []protocol.Operation
	appendScalar := func(field string, current any, currentPresent bool, desired any, desiredPresent bool) error {
		currentRaw, err := json.Marshal(current)
		if err != nil {
			return err
		}
		desiredRaw, err := json.Marshal(desired)
		if err != nil {
			return err
		}
		if currentPresent == desiredPresent && (!desiredPresent || string(currentRaw) == string(desiredRaw)) {
			return nil
		}
		if !desiredPresent {
			op := base(protocol.OpFieldClear)
			op.Field = field
			operations = append(operations, op)
			return nil
		}
		op := base(protocol.OpFieldSet)
		op.Field, op.Value = field, desiredRaw
		operations = append(operations, op)
		return nil
	}

	if err := appendScalar("title", intent.Current.Title, intent.Current.Title != "", intent.Desired.Title, true); err != nil {
		return nil, err
	}
	desiredStatus, desiredCategory, err := v3Lifecycle(intent.Desired.Status)
	if err != nil {
		return nil, err
	}
	suppressV2Lifecycle := protocolDelta != nil && (protocolDelta.Lifecycle != nil || protocolDelta.Delete != nil && protocolDelta.Delete.Action == TaskDeletePurge)
	if !suppressV2Lifecycle {
		if intent.Current.Status != desiredStatus || intent.Current.StatusCategory != desiredCategory || intent.Current.StatusReason != intent.Desired.StatusReason {
			lifecycle := materializer.LifecycleTransitionPayload{
				Status: desiredStatus, StatusCategory: desiredCategory, Reason: intent.Desired.StatusReason,
				// Why the task closed, which the V2 document records apart from
				// why it is in its current status.
				CloseReason: intent.Desired.CloseReason,
			}
			if intent.Current.ID == "" && intent.Import != nil {
				lifecycle.AssertedStartedAt = timestampPointer(intent.Desired.StartedAt)
				lifecycle.AssertedClaimedAt = timestampPointer(intent.Desired.ClaimedAt)
				lifecycle.AssertedBlockedAt = timestampPointer(intent.Desired.BlockedAt)
				lifecycle.AssertedReviewedAt = timestampPointer(intent.Desired.ReviewedAt)
				lifecycle.AssertedClosedAt = timestampPointer(intent.Desired.ClosedAt)
			}
			payload, _ := json.Marshal(lifecycle)
			op := base(protocol.OpLifecycleTransition)
			op.Value = payload
			operations = append(operations, op)
		}
	}

	for _, scalar := range []struct {
		field          string
		current        any
		currentPresent bool
		desired        any
		desiredPresent bool
	}{
		{"created_by", intent.Current.CreatedBy, intent.Current.CreatedBy != "", intent.Desired.CreatedBy, intent.Desired.CreatedBy != ""},
		{"description", intent.Current.Description, intent.Current.Description != "", intent.Desired.Description, intent.Desired.Description != ""},
		{"issue_type", intent.Current.IssueType, intent.Current.IssueType != "", intent.Desired.IssueType, intent.Desired.IssueType != ""},
		{"assignee", intent.Current.Assignee, intent.Current.Assignee != "", intent.Desired.Assignee, intent.Desired.Assignee != ""},
		{"owner", intent.Current.Owner, intent.Current.Owner != "", intent.Desired.Owner, intent.Desired.Owner != ""},
		{"blocker_description", intent.Current.BlockerDescription, intent.Current.BlockerDescription != "", intent.Desired.BlockerDescription, intent.Desired.BlockerDescription != ""},
		{"acceptance_criteria", intent.Current.AcceptanceCriteria, intent.Current.AcceptanceCriteria != "", intent.Desired.AcceptanceCriteria, intent.Desired.AcceptanceCriteria != ""},
		{"notes", intent.Current.Notes, intent.Current.Notes != "", intent.Desired.Notes, intent.Desired.Notes != ""},
		{"project", intent.Current.Project, intent.Current.Project != "", intent.Desired.Project, intent.Desired.Project != ""},
		{"queue", intent.Current.Queue, intent.Current.Queue != "", intent.Desired.Queue, intent.Desired.Queue != ""},
		{"branch", intent.Current.Branch, intent.Current.Branch != "", intent.Desired.Branch, intent.Desired.Branch != ""},
	} {
		if err := appendScalar(scalar.field, scalar.current, scalar.currentPresent, scalar.desired, scalar.desiredPresent); err != nil {
			return nil, err
		}
	}
	currentPriority, desiredPriority, desiredPrioritySet, err := priorityValues(intent.Current.Priority, intent.Desired.Priority)
	if err != nil {
		return nil, err
	}
	if err := appendScalar("priority", currentPriority, intent.Current.Priority != nil, desiredPriority, desiredPrioritySet); err != nil {
		return nil, err
	}
	currentCreated := int64Value(intent.Current.CreatedAt)
	desiredCreated, desiredCreatedSet := timestampValue(intent.Desired.Created)
	if err := appendScalar("created_at", currentCreated, intent.Current.CreatedAt != nil, desiredCreated, desiredCreatedSet); err != nil {
		return nil, err
	}
	// The V2 model records who created a task and when it last changed, and the
	// compatibility projection is read back from V3 alone. Both are therefore
	// carried explicitly, exactly like created_at: neither is derivable from
	// operation provenance, because a dual-write operation is signed by the
	// coordinator rather than by the caller the legacy document names.
	currentUpdated := int64Value(intent.Current.UpdatedAt)
	desiredUpdated, desiredUpdatedSet := timestampValue(intent.Desired.Updated)
	if err := appendScalar("updated_at", currentUpdated, intent.Current.UpdatedAt != nil, desiredUpdated, desiredUpdatedSet); err != nil {
		return nil, err
	}

	currentMetadata := intent.Current.Metadata
	desiredMetadata := issueMetadata(intent.Desired.Metadata)
	metadataKeys := unionKeys(currentMetadata, desiredMetadata)
	for _, key := range metadataKeys {
		if key == protocol.DisplayAliasMetadataKey {
			continue
		}
		currentValue, currentPresent := currentMetadata[key]
		value, present := desiredMetadata[key]
		if err := appendScalar("metadata/"+key, currentValue, currentPresent, value, present); err != nil {
			return nil, err
		}
	}

	liveAdds := liveSetAdds(intent.ReplayBasis)
	richPlan, err := compileRichOperationPlan(intent, protocolDelta, base, liveAdds)
	if err != nil {
		return nil, err
	}
	currentDisplayAlias, currentDisplayAliasPresent := currentMetadata[protocol.DisplayAliasMetadataKey]
	desiredDisplayAlias, desiredDisplayAliasPresent := desiredMetadata[protocol.DisplayAliasMetadataKey]
	if currentDisplayAliasPresent && (!desiredDisplayAliasPresent || desiredDisplayAlias != currentDisplayAlias) {
		return nil, fmt.Errorf("permanent display alias cannot be changed or cleared")
	}
	if desiredDisplayAliasPresent && !richSetContainsAfterDelta(intent.Current.Aliases, protocolDelta, protocol.TaskFieldAliases, desiredDisplayAlias) {
		return nil, fmt.Errorf("%s must name a surviving alias", protocol.DisplayAliasMetadataKey)
	}
	operations = append(operations, richPlan.scalars...)
	for _, set := range []struct {
		field   string
		current []string
		desired []string
	}{
		{"labels", intent.Current.Labels, intent.Desired.Labels},
		{"commits", intent.Current.Commits, intent.Desired.Commits},
		{"pull_requests", intent.Current.PullRequests, intent.Desired.PullRequests},
	} {
		adds, removes := stringSetDiff(set.current, set.desired)
		for _, value := range adds {
			op := base(protocol.OpSetAdd)
			op.Field = set.field
			op.ElementID = stableMutationID("set", set.field, value)
			op.Value, _ = json.Marshal(value)
			operations = append(operations, op)
		}
		for _, value := range removes {
			matches := observedSetAdds(liveAdds, set.field, value)
			if len(matches) == 0 {
				return nil, fmt.Errorf("cannot remove %s value %q without replay-basis add provenance", set.field, value)
			}
			for _, match := range matches {
				op := base(protocol.OpSetRemove)
				op.Field, op.ElementID = set.field, match.ElementID
				op.ObservedAdds = append([]string(nil), match.Dots...)
				operations = append(operations, op)
			}
		}
	}
	operations = append(operations, richPlan.removes...)
	operations = append(operations, richPlan.adds...)
	if desiredDisplayAliasPresent && (!currentDisplayAliasPresent || currentDisplayAlias != desiredDisplayAlias) {
		if err := appendScalar("metadata/"+protocol.DisplayAliasMetadataKey, currentDisplayAlias, currentDisplayAliasPresent, desiredDisplayAlias, true); err != nil {
			return nil, err
		}
	}
	if richPlan.lifecycle != nil {
		operations = append(operations, *richPlan.lifecycle)
	}

	delta := intent.DependencyDelta
	if delta == nil && intent.Current.ID == "" {
		// New/import seeds deliberately translate their representable V2 input;
		// ordinary mutations never infer removals from the lossy projection.
		seed, err := legacyDependencyDelta(intent.CommandID, intent.Desired.Id, nil, intent.Desired.Dependencies)
		if err != nil {
			return nil, err
		}
		delta = &seed
	}
	if delta != nil {
		dependencyOps, err := compileDependencyDelta(base, *delta)
		if err != nil {
			return nil, err
		}
		operations = append(operations, dependencyOps...)
	}

	checkpointOps, err := compileCheckpoints(base, intent.Current.Checkpoints, intent.Desired.Checkpoints, intent.Current.ID == "" && intent.Import != nil)
	if err != nil {
		return nil, err
	}
	operations = append(operations, checkpointOps...)

	evidenceOps, err := compileEvidence(base, intent.Current.Evidence, intent.Desired.Evidence, liveAdds)
	if err != nil {
		return nil, err
	}
	operations = append(operations, evidenceOps...)

	reviewOps, err := compileReview(base, intent.Current.Review, intent.Desired.Review, intent.Current.ID == "" && intent.Import != nil, timestampPointer(intent.Desired.ReviewedAt))
	if err != nil {
		return nil, err
	}
	operations = append(operations, reviewOps...)

	gateOps, err := compileQualityGate(base, intent.Current.QualityGate, intent.Desired.QualityGate)
	if err != nil {
		return nil, err
	}
	operations = append(operations, gateOps...)

	executionOps, err := compileExecutions(base, intent.Current.ExecutionAttempts, intent.Desired.ExecutionAttempts, intent.Current.ID == "" && intent.Import != nil)
	if err != nil {
		return nil, err
	}
	operations = append(operations, executionOps...)

	sessionOps, err := compileAgentSessions(base, intent.Current.AgentSessions, intent.Desired.AgentSessions, intent.Current.ID == "" && intent.Import != nil)
	if err != nil {
		return nil, err
	}
	operations = append(operations, sessionOps...)

	if richPlan.delete != nil {
		operations = append(operations, *richPlan.delete)
	}
	// The pin travels only on the operations a configuration governs. Pinning
	// unrelated operations would make evidence look broader than the validation
	// that produced it.
	if intent.Workflow != "" && intent.WorkflowEventID != "" {
		for index := range operations {
			if protocol.WorkflowGovernedOperation(operations[index].Op, operations[index].Field) {
				operations[index].Workflow = intent.Workflow
				operations[index].WorkflowEventID = intent.WorkflowEventID
			}
		}
	}
	return operations, nil
}

func cloneImportMetadata(input *protocol.ImportMetadata) *protocol.ImportMetadata {
	if input == nil {
		return nil
	}
	copy := *input
	return &copy
}

func v3Lifecycle(status beadspb.Status) (string, protocol.StatusCategory, error) {
	switch status {
	case beadspb.Status_STATUS_OPEN:
		return "open", protocol.StatusUnstarted, nil
	case beadspb.Status_STATUS_IN_PROGRESS:
		return "in_progress", protocol.StatusStarted, nil
	case beadspb.Status_STATUS_BLOCKED:
		return "blocked", protocol.StatusStarted, nil
	case beadspb.Status_STATUS_CLOSED:
		return "closed", protocol.StatusCompleted, nil
	case beadspb.Status_STATUS_DEFERRED:
		return "deferred", protocol.StatusBacklog, nil
	default:
		return "", "", fmt.Errorf("desired status is required")
	}
}

func priorityValues(current *int32, desired beadspb.Priority) (int32, int32, bool, error) {
	var currentValue int32
	if current != nil {
		currentValue = *current
	}
	switch desired {
	case beadspb.Priority_PRIORITY_UNSPECIFIED:
		return currentValue, 0, false, nil
	case beadspb.Priority_PRIORITY_P0:
		return currentValue, 0, true, nil
	case beadspb.Priority_PRIORITY_P1:
		return currentValue, 1, true, nil
	case beadspb.Priority_PRIORITY_P2:
		return currentValue, 2, true, nil
	case beadspb.Priority_PRIORITY_P3:
		return currentValue, 3, true, nil
	case beadspb.Priority_PRIORITY_P4:
		return currentValue, 4, true, nil
	case beadspb.Priority_PRIORITY_P9:
		return currentValue, 9, true, nil
	default:
		return 0, 0, false, fmt.Errorf("unsupported desired priority %d", desired)
	}
}

func timestampValue(value *timestamppb.Timestamp) (int64, bool) {
	if value == nil {
		return 0, false
	}
	return value.AsTime().Unix(), true
}

func timestampPointer(value *timestamppb.Timestamp) *int64 {
	seconds, ok := timestampValue(value)
	if !ok {
		return nil
	}
	return &seconds
}

func int64Value(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

func issueMetadata(metadata *beadspb.Metadata) map[string]string {
	result := map[string]string{}
	if metadata == nil {
		return result
	}
	for key, value := range metadata.Custom {
		// taskmodel.Normalize derives the legacy repository mirror from the
		// protocol-native repository field. It is not an independent V3 scalar.
		if key == "nip34.repo_addr" {
			continue
		}
		result[key] = value
	}
	for _, entry := range []struct{ key, value string }{
		{"jiraKey", metadata.JiraKey}, {"jiraId", metadata.JiraId}, {"jiraIssueType", metadata.JiraIssueType},
	} {
		if entry.value != "" {
			result[entry.key] = entry.value
		}
	}
	if len(metadata.Repositories) != 0 {
		result["repositories"] = strings.Join(metadata.Repositories, ",")
	}
	return result
}

func unionKeys(left, right map[string]string) []string {
	keys := make(map[string]struct{}, len(left)+len(right))
	for key := range left {
		keys[key] = struct{}{}
	}
	for key := range right {
		keys[key] = struct{}{}
	}
	out := make([]string, 0, len(keys))
	for key := range keys {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func stringSetDiff(current, desired []string) (adds, removes []string) {
	left, right := make(map[string]struct{}), make(map[string]struct{})
	for _, value := range current {
		left[value] = struct{}{}
	}
	for _, value := range desired {
		right[value] = struct{}{}
	}
	for value := range right {
		if _, ok := left[value]; !ok {
			adds = append(adds, value)
		}
	}
	for value := range left {
		if _, ok := right[value]; !ok {
			removes = append(removes, value)
		}
	}
	sort.Strings(adds)
	sort.Strings(removes)
	return adds, removes
}

type liveSetAdd struct {
	Field, ElementID, Value string
	Dots                    []string
}

func liveSetAdds(basis *materializer.ReplayBasis) []liveSetAdd {
	if basis == nil {
		return nil
	}
	type key struct{ field, element, value string }
	adds := map[key]map[string]struct{}{}
	for _, node := range basis.Nodes {
		op := node.Context.Operation
		switch op.Op {
		case protocol.OpSetAdd:
			var value string
			if json.Unmarshal(op.Value, &value) == nil {
				k := key{op.Field, op.ElementID, value}
				if adds[k] == nil {
					adds[k] = map[string]struct{}{}
				}
				adds[k][node.Context.EventID] = struct{}{}
			}
		case protocol.OpEvidenceAttach:
			k := key{"evidence", node.Context.EventID, string(op.Value)}
			if adds[k] == nil {
				adds[k] = map[string]struct{}{}
			}
			adds[k][node.Context.EventID] = struct{}{}
		case protocol.OpSetRemove:
			for k := range adds {
				if k.field == op.Field && k.element == op.ElementID {
					for _, dot := range op.ObservedAdds {
						delete(adds[k], dot)
					}
				}
			}
		}
	}
	out := make([]liveSetAdd, 0, len(adds))
	for k, dots := range adds {
		if len(dots) == 0 {
			continue
		}
		item := liveSetAdd{Field: k.field, ElementID: k.element, Value: k.value}
		for dot := range dots {
			item.Dots = append(item.Dots, dot)
		}
		sort.Strings(item.Dots)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Field != out[j].Field {
			return out[i].Field < out[j].Field
		}
		if out[i].Value != out[j].Value {
			return out[i].Value < out[j].Value
		}
		return out[i].ElementID < out[j].ElementID
	})
	return out
}

func observedSetAdds(adds []liveSetAdd, field, value string) []liveSetAdd {
	var out []liveSetAdd
	for _, add := range adds {
		if add.Field == field && add.Value == value {
			out = append(out, add)
		}
	}
	return out
}

func taskDeltaHasScalar(delta *TaskProtocolDelta, field protocol.TaskMutationField) bool {
	if delta == nil {
		return false
	}
	for _, mutation := range delta.Scalars {
		if mutation.Field == field {
			return true
		}
	}
	return false
}

func richSetContainsAfterDelta(current []string, delta *TaskProtocolDelta, field protocol.TaskMutationField, target string) bool {
	values := stringSet(current)
	if delta != nil {
		for _, mutation := range delta.Sets {
			if mutation.Field != field {
				continue
			}
			if mutation.Set != nil {
				values = stringSet(*mutation.Set)
			}
			for _, value := range mutation.Removes {
				delete(values, value)
			}
			for _, value := range mutation.Adds {
				values[value] = struct{}{}
			}
		}
	}
	_, ok := values[target]
	return ok
}

func compileDependencyDelta(base func(protocol.OperationName) protocol.Operation, delta dependency.EdgeDelta) ([]protocol.Operation, error) {
	canonical, err := dependency.NormalizeDelta(dependency.MutationRequest{
		SourceTaskID: base(protocol.OpDependencyAdd).TaskID, CommandID: "already-assigned", Delta: delta,
	})
	if err != nil {
		return nil, err
	}
	operations := make([]protocol.Operation, 0, len(canonical.Removes)+len(canonical.Adds))
	for _, edgeID := range canonical.Removes {
		op := base(protocol.OpDependencyRemove)
		op.EdgeID = edgeID
		operations = append(operations, op)
	}
	for _, edge := range canonical.Adds {
		if edge.Type == string(dependency.RelationParentChild) {
			return nil, fmt.Errorf("parent-child dependencies are derived from parent_id; mutate the parent field instead")
		}
		op := base(protocol.OpDependencyAdd)
		copy := edge
		copy.Metadata = append(json.RawMessage(nil), edge.Metadata...)
		op.Edge = &copy
		operations = append(operations, op)
	}
	return operations, nil
}

// legacyDependencyDelta resolves the four-type V2 compatibility mutation
// against exact live V3 edges. It ignores every V3-only relation/target and
// rejects ambiguous shorthand removals.
func legacyDependencyDelta(commandID, taskID string, current []protocol.TaskDependency, desired []*beadspb.Dependency) (dependency.EdgeDelta, error) {
	type desiredEdge struct {
		source, target, typ string
		metadata            json.RawMessage
	}
	wanted := map[string]desiredEdge{}
	for _, item := range desired {
		if item == nil || !v2DependencyRelation(item.Type) || !localDependencyTarget(item.DependsOnId) {
			continue
		}
		key := item.DependsOnId + "\x00" + item.Type
		metadata := json.RawMessage(nil)
		if strings.TrimSpace(item.Metadata) != "" {
			var value map[string]any
			if err := json.Unmarshal([]byte(item.Metadata), &value); err != nil || value == nil {
				return dependency.EdgeDelta{}, fmt.Errorf("dependency %q metadata must be a JSON object", key)
			}
			metadata, _ = json.Marshal(value)
		}
		wanted[key] = desiredEdge{source: item.IssueId, target: item.DependsOnId, typ: item.Type, metadata: metadata}
	}
	existing := map[string][]protocol.TaskDependency{}
	for _, item := range current {
		if !v2DependencyRelation(item.Type) || !localDependencyTarget(item.Target) {
			continue
		}
		key := item.Target + "\x00" + item.Type
		existing[key] = append(existing[key], item)
	}
	keys := make([]string, 0, len(existing)+len(wanted))
	seen := map[string]struct{}{}
	for key := range existing {
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for key := range wanted {
		if _, ok := seen[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	delta := dependency.EdgeDelta{}
	for _, key := range keys {
		live := existing[key]
		desiredEdge, hasDesired := wanted[key]
		var currentMetadata json.RawMessage
		allSame := len(live) != 0
		for index, edge := range live {
			metadata := edge.Metadata
			if len(metadata) != 0 {
				var value map[string]any
				if json.Unmarshal(metadata, &value) == nil {
					metadata, _ = json.Marshal(value)
				}
			}
			if index == 0 {
				currentMetadata = metadata
			} else if string(currentMetadata) != string(metadata) {
				allSame = false
			}
		}
		if len(live) > 1 && (!hasDesired || !allSame || string(currentMetadata) != string(desiredEdge.metadata)) {
			return dependency.EdgeDelta{}, fmt.Errorf("dependency %q resolves to multiple live edges; use remove_edge_ids", key)
		}
		same := len(live) != 0 && hasDesired && allSame && string(currentMetadata) == string(desiredEdge.metadata)
		if len(live) == 1 && (!hasDesired || !same) {
			delta.Removes = append(delta.Removes, live[0].EdgeID)
		}
		if hasDesired && !same {
			source := desiredEdge.source
			if source == "" {
				source = taskID
			}
			delta.Adds = append(delta.Adds, protocol.DependencyEdge{
				// key is target+"\x00"+typ; pass the components separately so the
				// embedded NUL is the part separator rather than an ambiguous byte
				// inside a single part (identical hash for NUL-free inputs).
				ID: stableMutationID("edge", commandID, desiredEdge.target, desiredEdge.typ), Source: source, Target: desiredEdge.target,
				Type: desiredEdge.typ, Metadata: desiredEdge.metadata,
			})
		}
	}
	return dependency.NormalizeDelta(dependency.MutationRequest{SourceTaskID: taskID, CommandID: commandID, Delta: delta})
}

func v2DependencyRelation(value string) bool {
	switch value {
	case "blocks", "blocked-by", "parent-child", "discovered-from":
		return true
	default:
		return false
	}
}

func localDependencyTarget(value string) bool {
	target, err := dependency.NormalizeTarget(value)
	return err == nil && target.Kind == dependency.TargetLocalTask
}

func compileCheckpoints(base func(protocol.OperationName) protocol.Operation, current []protocol.TaskCheckpointRecord, desired []*beadspb.Checkpoint, importedSeed bool) ([]protocol.Operation, error) {
	existing := map[string]protocol.TaskCheckpointRecord{}
	for _, checkpoint := range current {
		existing[checkpoint.ID] = checkpoint
	}
	items := append([]*beadspb.Checkpoint(nil), desired...)
	sort.Slice(items, func(i, j int) bool {
		if items[i] == nil {
			return false
		}
		if items[j] == nil {
			return true
		}
		return items[i].Id < items[j].Id
	})
	var operations []protocol.Operation
	for _, checkpoint := range items {
		if checkpoint == nil {
			continue
		}
		if _, ok := existing[checkpoint.Id]; ok {
			continue
		}
		payload := materializer.CheckpointAppendPayload{
			ID: checkpoint.Id, Status: checkpoint.Status, Actor: checkpoint.Actor, Summary: checkpoint.Summary,
		}
		if importedSeed {
			payload.AssertedCreatedAt = timestampPointer(checkpoint.CreatedAt)
		}
		for _, artifact := range checkpoint.Evidence {
			payload.Evidence = append(payload.Evidence, protocolArtifact(artifact))
		}
		raw, _ := json.Marshal(payload)
		op := base(protocol.OpCheckpointAppend)
		op.Value = raw
		operations = append(operations, op)
	}
	return operations, nil
}

func compileEvidence(base func(protocol.OperationName) protocol.Operation, current []protocol.TaskArtifact, desired []*beadspb.ArtifactReference, live []liveSetAdd) ([]protocol.Operation, error) {
	currentByKey, desiredByKey := map[string]protocol.TaskArtifact{}, map[string]protocol.TaskArtifact{}
	for _, artifact := range current {
		raw, _ := json.Marshal(artifact)
		currentByKey[string(raw)] = artifact
	}
	for _, artifact := range desired {
		if artifact != nil {
			converted := protocolArtifact(artifact)
			raw, _ := json.Marshal(converted)
			desiredByKey[string(raw)] = converted
		}
	}
	keys := make([]string, 0, len(currentByKey)+len(desiredByKey))
	seen := map[string]struct{}{}
	for key := range currentByKey {
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for key := range desiredByKey {
		if _, ok := seen[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var operations []protocol.Operation
	for _, key := range keys {
		_, hasCurrent := currentByKey[key]
		desiredArtifact, hasDesired := desiredByKey[key]
		if hasDesired && !hasCurrent {
			raw, _ := json.Marshal(desiredArtifact)
			op := base(protocol.OpEvidenceAttach)
			op.Value = raw
			operations = append(operations, op)
		}
		if hasCurrent && !hasDesired {
			matches := observedSetAdds(live, "evidence", key)
			if len(matches) == 0 {
				return nil, fmt.Errorf("cannot remove evidence without replay-basis add provenance")
			}
			for _, match := range matches {
				op := base(protocol.OpSetRemove)
				op.Field, op.ElementID, op.ObservedAdds = "evidence", match.ElementID, append([]string(nil), match.Dots...)
				operations = append(operations, op)
			}
		}
	}
	return operations, nil
}

func compileReview(base func(protocol.OperationName) protocol.Operation, current *protocol.TaskReview, desired *beadspb.Review, importedSeed bool, assertedReviewedAt *int64) ([]protocol.Operation, error) {
	if desired == nil {
		if current != nil {
			return nil, fmt.Errorf("review state cannot be cleared by the frozen operation vocabulary")
		}
		return nil, nil
	}
	wanted := protocol.TaskReview{Required: desired.Required, Requirements: append([]string(nil), desired.Requirements...), Reviewer: desired.Reviewer, State: desired.State}
	if current != nil && reflect.DeepEqual(*current, wanted) {
		return nil, nil
	}
	if !desired.Required || len(desired.Requirements) == 0 {
		return nil, fmt.Errorf("review mutation requires a requested review with requirements")
	}
	var operations []protocol.Operation
	needRequest := current == nil || !reflect.DeepEqual(current.Requirements, desired.Requirements) || current.Reviewer != desired.Reviewer
	if needRequest {
		payload := materializer.ReviewRequestPayload{Reviewer: desired.Reviewer, Requirements: append([]string(nil), desired.Requirements...)}
		if importedSeed {
			payload.AssertedReviewedAt = assertedReviewedAt
		}
		raw, _ := json.Marshal(payload)
		op := base(protocol.OpReviewRequest)
		op.Value = raw
		operations = append(operations, op)
	}
	switch desired.State {
	case "", "requested":
		return operations, nil
	case "approved", "rejected":
		name := protocol.OpReviewApprove
		if desired.State == "rejected" {
			name = protocol.OpReviewReject
		}
		payload := materializer.ReviewDecisionPayload{Reviewer: desired.Reviewer}
		if importedSeed {
			payload.AssertedReviewedAt = assertedReviewedAt
		}
		raw, _ := json.Marshal(payload)
		op := base(name)
		op.Value = raw
		operations = append(operations, op)
		return operations, nil
	default:
		return nil, fmt.Errorf("unsupported review state %q", desired.State)
	}
}

func compileQualityGate(base func(protocol.OperationName) protocol.Operation, current *protocol.TaskQualityGate, desired *beadspb.QualityGate) ([]protocol.Operation, error) {
	if desired == nil {
		if current != nil {
			return nil, fmt.Errorf("quality gate cannot be cleared by the frozen operation vocabulary")
		}
		return nil, nil
	}
	wanted := protocol.TaskQualityGate{Required: desired.Required, State: desired.State, Source: desired.Source, Reason: desired.Reason}
	if desired.CheckedAt != nil {
		value := desired.CheckedAt.AsTime().Unix()
		wanted.CheckedAt = &value
	}
	for _, artifact := range desired.Evidence {
		wanted.Evidence = append(wanted.Evidence, protocolArtifact(artifact))
	}
	if current != nil && reflect.DeepEqual(*current, wanted) {
		return nil, nil
	}
	if !desired.Required || desired.State == "" {
		return nil, fmt.Errorf("quality gate mutation requires a required gate with a state")
	}
	// A gate with no source has not been answered by anything: it is the
	// requirement `quality_required` asks for on create, and it compiles to the
	// requirement operation rather than to an answer nobody gave (nostrig-i6q).
	name := protocol.OpQualityRespond
	payload := materializer.QualityGatePayload{State: desired.State, Source: desired.Source, Reason: desired.Reason, Evidence: wanted.Evidence}
	if strings.TrimSpace(desired.Source) == "" {
		if len(wanted.Evidence) != 0 {
			return nil, fmt.Errorf("a quality gate with evidence must name the source that produced it")
		}
		name = protocol.OpQualityRequire
		payload.Evidence = nil
	}
	raw, _ := json.Marshal(payload)
	op := base(name)
	op.Value = raw
	return []protocol.Operation{op}, nil
}

// compileAgentSessions mirrors compileExecutions for the session family.
//
// A dispatch records both: the attempt an agent will make and the session it
// works within. Only the attempt had operations, so every dispatch that named a
// session projected a task whose sessions the V3 state could not reproduce, and
// strict shadow equivalence refused it (nostrig-i6q).
func compileAgentSessions(base func(protocol.OperationName) protocol.Operation, current []protocol.TaskAgentSession, desired []*beadspb.AgentSessionReference, importedSeed bool) ([]protocol.Operation, error) {
	existing := make(map[string]protocol.TaskAgentSession, len(current))
	for _, session := range current {
		existing[session.ID] = session
	}
	wanted := make(map[string]protocol.TaskAgentSession, len(desired))
	for _, session := range desired {
		if session == nil || strings.TrimSpace(session.Id) == "" {
			continue
		}
		converted := protocol.TaskAgentSession{ID: session.Id, Agent: session.Agent, Status: session.Status}
		if session.StartedAt != nil {
			started := session.StartedAt.AsTime().Unix()
			converted.StartedAt = &started
		}
		if session.EndedAt != nil {
			ended := session.EndedAt.AsTime().Unix()
			converted.EndedAt = &ended
		}
		if session.Transcript != nil {
			transcript := protocolArtifact(session.Transcript)
			converted.Transcript = &transcript
		}
		wanted[converted.ID] = converted
	}
	for id := range existing {
		if _, ok := wanted[id]; !ok {
			return nil, fmt.Errorf("agent session %s cannot be removed by the frozen operation vocabulary", id)
		}
	}
	ids := make([]string, 0, len(wanted))
	for id := range wanted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var operations []protocol.Operation
	for _, id := range ids {
		currentSession, exists := existing[id]
		desiredSession := wanted[id]
		if exists && reflect.DeepEqual(currentSession, desiredSession) {
			continue
		}
		payload := materializer.AgentSessionPayload{
			ID: desiredSession.ID, Agent: desiredSession.Agent, Status: desiredSession.Status,
			Transcript: desiredSession.Transcript,
		}
		if importedSeed {
			payload.AssertedStartedAt = desiredSession.StartedAt
			payload.AssertedEndedAt = desiredSession.EndedAt
		}
		name := protocol.OpSessionStart
		if exists {
			name = protocol.OpSessionUpdate
		}
		if desiredSession.EndedAt != nil && (!exists || currentSession.EndedAt == nil) {
			if !exists {
				startPayload := payload
				startPayload.Status = "active"
				startRaw, _ := json.Marshal(startPayload)
				start := base(protocol.OpSessionStart)
				start.Value = startRaw
				operations = append(operations, start)
			}
			name = protocol.OpSessionEnd
		}
		raw, _ := json.Marshal(payload)
		op := base(name)
		op.Value = raw
		operations = append(operations, op)
	}
	return operations, nil
}

func compileExecutions(base func(protocol.OperationName) protocol.Operation, current []protocol.TaskExecution, desired []*beadspb.ExecutionAttempt, importedSeed bool) ([]protocol.Operation, error) {
	existing := make(map[string]protocol.TaskExecution, len(current))
	for _, execution := range current {
		existing[execution.ID] = execution
	}
	wanted := make(map[string]protocol.TaskExecution, len(desired))
	for _, execution := range desired {
		if execution == nil {
			continue
		}
		converted := protocol.TaskExecution{
			ID: execution.Id, Agent: execution.Agent, AgentSession: execution.AgentSession,
			Status: execution.Status, Branch: execution.Branch, Commits: append([]string(nil), execution.Commits...),
			PullRequests: append([]string(nil), execution.PullRequests...), StatusReason: execution.StatusReason,
		}
		if execution.StartedAt != nil {
			value := execution.StartedAt.AsTime().Unix()
			converted.StartedAt = &value
		}
		if execution.EndedAt != nil {
			value := execution.EndedAt.AsTime().Unix()
			converted.EndedAt = &value
		}
		for _, artifact := range execution.Patches {
			converted.Patches = append(converted.Patches, protocolArtifact(artifact))
		}
		for _, artifact := range execution.Evidence {
			converted.Evidence = append(converted.Evidence, protocolArtifact(artifact))
		}
		wanted[converted.ID] = converted
	}
	for id := range existing {
		if _, ok := wanted[id]; !ok {
			return nil, fmt.Errorf("execution %q cannot be removed by the frozen operation vocabulary", id)
		}
	}
	ids := make([]string, 0, len(wanted))
	for id := range wanted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var operations []protocol.Operation
	for _, id := range ids {
		currentExecution, exists := existing[id]
		desiredExecution := wanted[id]
		if exists && reflect.DeepEqual(currentExecution, desiredExecution) {
			continue
		}
		payload := materializer.ExecutionPayload{
			ID: desiredExecution.ID, Agent: desiredExecution.Agent, AgentSession: desiredExecution.AgentSession,
			Status: desiredExecution.Status, Branch: desiredExecution.Branch,
			Commits: append([]string(nil), desiredExecution.Commits...), Patches: desiredExecution.Patches,
			PullRequests: append([]string(nil), desiredExecution.PullRequests...), Evidence: desiredExecution.Evidence,
			StatusReason: desiredExecution.StatusReason,
		}
		if importedSeed {
			payload.AssertedStartedAt = desiredExecution.StartedAt
			payload.AssertedEndedAt = desiredExecution.EndedAt
		}
		name := protocol.OpExecutionStart
		if exists {
			name = protocol.OpExecutionUpdate
		}
		if desiredExecution.EndedAt != nil {
			if !exists {
				startPayload := payload
				startPayload.Status = "started"
				startRaw, _ := json.Marshal(startPayload)
				start := base(protocol.OpExecutionStart)
				start.Value = startRaw
				operations = append(operations, start)
			}
			name = protocol.OpExecutionEnd
		}
		raw, _ := json.Marshal(payload)
		op := base(name)
		op.Value = raw
		operations = append(operations, op)
	}
	return operations, nil
}

func protocolArtifact(input *beadspb.ArtifactReference) protocol.TaskArtifact {
	if input == nil {
		return protocol.TaskArtifact{}
	}
	return protocol.TaskArtifact{Kind: input.Kind, URL: input.Url, SHA256: input.Sha256, MediaType: input.MediaType, SizeBytes: input.SizeBytes, Name: input.Name, Reference: input.Reference}
}

func stableMutationID(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		if strings.IndexByte(part, 0) >= 0 {
			// The parts are joined with a NUL separator, so a part that itself
			// contains a NUL is indistinguishable from the boundary between two
			// parts: "task-b\x00blocks" as one part hashes identically to the two
			// parts "task-b","blocks". A NUL in a task id, coordinate or relation
			// name is never legitimate input, so reject it at construction rather
			// than let two distinct mutations collide on a dedup identifier.
			panic(fmt.Sprintf("stableMutationID: part %q contains the NUL separator; pass its components as separate parts", part))
		}
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
