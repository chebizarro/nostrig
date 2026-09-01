package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// HierarchyMutationRequest is the coordinator-side preflight for a scalar
// parent change and optional permanent display-alias assignment.
type HierarchyMutationRequest struct {
	Repository         string
	TaskID             string
	ParentIdentifier   string
	ExpectedGeneration string
	TeamID             string
	AllocateDisplayID  bool
	Prefix             string
	PreferredAlias     string
	AllocationID       string
}

// HierarchyMutationResult pins the generation and task revisions used by the
// preflight. Reservation is nil for parent-only mutations.
type HierarchyMutationResult struct {
	GenerationID       string
	ParentTaskID       string
	SourceRevision     string
	ParentRevision     string
	DisplayReservation *indexstore.DisplayAliasReservation
}

type HierarchyCoordinatorService interface {
	PrepareHierarchyMutation(context.Context, HierarchyMutationRequest) (HierarchyMutationResult, error)
}

// IndexStoreHierarchyCoordinator validates parent mutations against one active
// indexed generation and reserves aliases before journal preparation.
type IndexStoreHierarchyCoordinator struct {
	Store indexstore.Store
}

type HierarchyGroupMember struct {
	TaskID            string `json:"task_id"`
	ParentTaskID      string `json:"parent_task_id,omitempty"`
	IssueType         string `json:"issue_type"`
	TeamID            string `json:"team_id,omitempty"`
	Prefix            string `json:"prefix,omitempty"`
	PreferredAlias    string `json:"preferred_alias,omitempty"`
	AllocationID      string `json:"allocation_id,omitempty"`
	AllocateDisplayID bool   `json:"allocate_display_id,omitempty"`
}

type HierarchyGroupRequest struct {
	Repository         string                 `json:"repository"`
	ExpectedGeneration string                 `json:"expected_generation,omitempty"`
	Members            []HierarchyGroupMember `json:"members"`
}

type HierarchyGroupResult struct {
	GenerationID string                               `json:"generation_id"`
	Reservations []indexstore.DisplayAliasReservation `json:"reservations"`
}

type HierarchyGroupCoordinatorService interface {
	PrepareHierarchyGroup(context.Context, HierarchyGroupRequest) (HierarchyGroupResult, error)
}

// PrepareHierarchyGroup validates the complete proposed hierarchy before one
// transactional, task-ID-ordered reservation pass.
func (c IndexStoreHierarchyCoordinator) PrepareHierarchyGroup(ctx context.Context, request HierarchyGroupRequest) (HierarchyGroupResult, error) {
	request.Repository = strings.TrimSpace(request.Repository)
	if c.Store == nil || request.Repository == "" || len(request.Members) == 0 {
		return HierarchyGroupResult{}, fmt.Errorf("hierarchy group store, repository, and members are required")
	}
	members := append([]HierarchyGroupMember(nil), request.Members...)
	for index := range members {
		members[index].TaskID = strings.TrimPrefix(strings.TrimSpace(members[index].TaskID), "task:")
		members[index].ParentTaskID = strings.TrimPrefix(strings.TrimSpace(members[index].ParentTaskID), "task:")
		members[index].IssueType = strings.TrimSpace(members[index].IssueType)
		if members[index].TaskID == "" || members[index].IssueType == "" {
			return HierarchyGroupResult{}, fmt.Errorf("hierarchy group task ID is required")
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].TaskID < members[j].TaskID })
	proposed := make(map[string]HierarchyGroupMember, len(members))
	for _, member := range members {
		if _, duplicate := proposed[member.TaskID]; duplicate {
			return HierarchyGroupResult{}, fmt.Errorf("duplicate hierarchy group task %s", member.TaskID)
		}
		proposed[member.TaskID] = member
	}
	result := HierarchyGroupResult{}
	if err := c.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository has no active generation", indexstore.ErrHierarchyInvalid)
		}
		if request.ExpectedGeneration != "" && request.ExpectedGeneration != generation {
			return fmt.Errorf("%w: active generation changed", indexstore.ErrGenerationChanged)
		}
		result.GenerationID = generation
		for _, member := range members {
			if _, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: request.Repository, TaskID: member.TaskID}, generation); err != nil {
				return err
			} else if found {
				return fmt.Errorf("%w: task %s already exists", indexstore.ErrHierarchyInvalid, member.TaskID)
			}
			seen := map[string]struct{}{member.TaskID: {}}
			parent := member.ParentTaskID
			for depth := 1; parent != ""; depth++ {
				if depth > indexstore.MaxHierarchyDepth {
					return indexstore.ErrHierarchyDepthLimit
				}
				if _, cycle := seen[parent]; cycle {
					return indexstore.ErrHierarchyCycle
				}
				seen[parent] = struct{}{}
				if proposedParent, ok := proposed[parent]; ok {
					if depth == 1 && proposedParent.IssueType != "epic" {
						return fmt.Errorf("%w: parent %s is not an epic", indexstore.ErrHierarchyInvalid, parent)
					}
					parent = proposedParent.ParentTaskID
					continue
				}
				record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: request.Repository, TaskID: parent}, generation)
				if err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("%w: hierarchy ancestor %s is missing", indexstore.ErrHierarchyInvalid, parent)
				}
				state, err := hierarchyTaskState(record)
				if err != nil {
					return err
				}
				if depth == 1 {
					if state.IssueType != "epic" {
						return fmt.Errorf("%w: parent %s is not an epic", indexstore.ErrHierarchyInvalid, parent)
					}
					if state.DeletedAt != nil || strings.EqualFold(strings.TrimSpace(state.Status), "purged") {
						return fmt.Errorf("%w: parent %s is deleted or purged", indexstore.ErrHierarchyInvalid, parent)
					}
				}
				parent = state.ParentID
			}
		}
		return nil
	}); err != nil {
		return HierarchyGroupResult{}, err
	}
	if err := c.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, member := range members {
			if !member.AllocateDisplayID {
				continue
			}
			allocationID := strings.TrimSpace(member.AllocationID)
			if allocationID == "" {
				return fmt.Errorf("allocation ID is required for task %s", member.TaskID)
			}
			reservation, err := tx.ReserveDisplayAlias(ctx, indexstore.DisplayAliasRequest{Repository: request.Repository, ExpectedGeneration: result.GenerationID, TeamID: member.TeamID, TaskID: member.TaskID, ParentTaskID: member.ParentTaskID, Prefix: member.Prefix, PreferredAlias: member.PreferredAlias, AllocationID: allocationID})
			if err != nil {
				return err
			}
			result.Reservations = append(result.Reservations, reservation)
		}
		return nil
	}); err != nil {
		return HierarchyGroupResult{}, err
	}
	return result, nil
}

func (c IndexStoreHierarchyCoordinator) PrepareHierarchyMutation(ctx context.Context, request HierarchyMutationRequest) (HierarchyMutationResult, error) {
	request.Repository = strings.TrimSpace(request.Repository)
	request.TaskID = strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	request.ParentIdentifier = strings.TrimSpace(request.ParentIdentifier)
	if c.Store == nil || request.Repository == "" || request.TaskID == "" {
		return HierarchyMutationResult{}, fmt.Errorf("hierarchy store, repository, and task ID are required")
	}
	result := HierarchyMutationResult{}
	err := c.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository has no active generation", indexstore.ErrHierarchyInvalid)
		}
		if request.ExpectedGeneration != "" && request.ExpectedGeneration != generation {
			return fmt.Errorf("%w: active generation changed from %s to %s", indexstore.ErrGenerationChanged, request.ExpectedGeneration, generation)
		}
		result.GenerationID = generation
		if source, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: request.Repository, TaskID: request.TaskID}, generation); err != nil {
			return err
		} else if found {
			result.SourceRevision = source.ProjectionRevision
		}
		if request.ParentIdentifier == "" {
			return nil
		}
		parentKey, found, err := tx.ResolveTaskIdentifier(ctx, generation, request.Repository, request.ParentIdentifier)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: parent %s was not found", indexstore.ErrHierarchyInvalid, request.ParentIdentifier)
		}
		if parentKey.TaskID == request.TaskID {
			return fmt.Errorf("%w: task cannot parent itself", indexstore.ErrHierarchyCycle)
		}
		result.ParentTaskID = parentKey.TaskID
		seen := map[string]struct{}{request.TaskID: {}}
		current := parentKey.TaskID
		for depth := 1; current != ""; depth++ {
			if depth > indexstore.MaxHierarchyDepth {
				return indexstore.ErrHierarchyDepthLimit
			}
			if _, duplicate := seen[current]; duplicate {
				return indexstore.ErrHierarchyCycle
			}
			seen[current] = struct{}{}
			record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: request.Repository, TaskID: current}, generation)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%w: hierarchy ancestor %s is missing", indexstore.ErrHierarchyInvalid, current)
			}
			state, err := hierarchyTaskState(record)
			if err != nil {
				return err
			}
			if depth == 1 {
				result.ParentRevision = record.ProjectionRevision
				if state.IssueType != "epic" {
					return fmt.Errorf("%w: parent %s is not an epic", indexstore.ErrHierarchyInvalid, current)
				}
				if state.DeletedAt != nil || strings.EqualFold(strings.TrimSpace(state.Status), "purged") {
					return fmt.Errorf("%w: parent %s is deleted or purged", indexstore.ErrHierarchyInvalid, current)
				}
			}
			current = state.ParentID
		}
		return nil
	})
	if err != nil {
		return HierarchyMutationResult{}, err
	}
	if !request.AllocateDisplayID {
		return result, nil
	}
	if strings.TrimSpace(request.AllocationID) == "" {
		return HierarchyMutationResult{}, fmt.Errorf("allocation ID is required")
	}
	var reservation indexstore.DisplayAliasReservation
	err = c.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		var err error
		reservation, err = tx.ReserveDisplayAlias(ctx, indexstore.DisplayAliasRequest{
			Repository: request.Repository, ExpectedGeneration: result.GenerationID,
			TeamID: request.TeamID, TaskID: request.TaskID, ParentTaskID: result.ParentTaskID,
			Prefix: request.Prefix, PreferredAlias: request.PreferredAlias, AllocationID: request.AllocationID,
		})
		return err
	})
	if err != nil {
		return HierarchyMutationResult{}, err
	}
	result.DisplayReservation = &reservation
	return result, nil
}

func prepareHierarchyMutation(
	ctx context.Context,
	h *Handler,
	params map[string]any,
	repository, taskID, currentParent, commandID string,
	delta *TaskProtocolDelta,
) (*TaskProtocolDelta, HierarchyMutationResult, error) {
	parentValue, hasParent := params["parent"]
	epicValue, hasEpic := params["epic"]
	if hasParent && hasEpic {
		return nil, HierarchyMutationResult{}, fmt.Errorf("parent and deprecated epic cannot be specified together")
	}
	parentSpecified := hasParent || hasEpic
	parentIdentifier := currentParent
	if parentSpecified {
		value := parentValue
		if hasEpic {
			value = epicValue
		}
		text, ok := value.(string)
		if !ok {
			return nil, HierarchyMutationResult{}, fmt.Errorf("parent must be a string")
		}
		parentIdentifier = strings.TrimSpace(text)
	}
	preferredAlias, err := optionalHierarchyString(params, "alias")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	prefix, err := optionalHierarchyString(params, "display_prefix")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	allocationID, err := optionalHierarchyString(params, "allocation_id")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	teamID, err := optionalHierarchyString(params, "team_id")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	expectedGeneration, err := optionalHierarchyString(params, "expected_generation")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	allocate, err := optionalHierarchyBool(params, "allocate_display_id")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	allocate = allocate || preferredAlias != "" || prefix != ""
	provisional, err := optionalHierarchyString(params, "provisional_alias")
	if err != nil {
		return nil, HierarchyMutationResult{}, err
	}
	if !parentSpecified && !allocate && provisional == "" {
		return delta, HierarchyMutationResult{}, nil
	}
	if h.Hierarchy == nil && (parentSpecified || allocate) && h.DualWrite != nil && h.DualWrite.Enabled {
		return nil, HierarchyMutationResult{}, fmt.Errorf("hierarchy coordinator is required for parent and display-alias mutations")
	}
	if h.Hierarchy == nil && allocate {
		return nil, HierarchyMutationResult{}, fmt.Errorf("hierarchy coordinator is required for display-alias allocation")
	}
	result := HierarchyMutationResult{ParentTaskID: parentIdentifier}
	if h.Hierarchy != nil && (parentSpecified || allocate) {
		if allocationID == "" {
			allocationID = commandID
		}
		result, err = h.Hierarchy.PrepareHierarchyMutation(ctx, HierarchyMutationRequest{
			Repository: repository, TaskID: taskID, ParentIdentifier: parentIdentifier,
			ExpectedGeneration: expectedGeneration,
			TeamID:             teamID, AllocateDisplayID: allocate, Prefix: prefix,
			PreferredAlias: preferredAlias, AllocationID: allocationID,
		})
		if err != nil {
			return nil, HierarchyMutationResult{}, err
		}
	}
	if delta == nil {
		delta = &TaskProtocolDelta{}
	}
	if parentSpecified {
		mutation := protocol.TaskScalarMutation{Field: protocol.TaskFieldParentID, Action: protocol.TaskScalarClear}
		if result.ParentTaskID != "" {
			mutation.Action = protocol.TaskScalarSet
			mutation.Value, _ = json.Marshal(result.ParentTaskID)
		}
		delta.Scalars = append(delta.Scalars, mutation)
	}
	aliases := []string{}
	if provisional != "" {
		aliases = append(aliases, provisional)
	}
	if result.DisplayReservation != nil {
		aliases = append(aliases, result.DisplayReservation.Alias)
	}
	if len(aliases) != 0 {
		delta.Sets = append(delta.Sets, protocol.TaskStringSetMutation{Field: protocol.TaskFieldAliases, Adds: aliases})
	}
	delta, err = normalizeTaskProtocolDelta(delta)
	return delta, result, err
}

func applyHierarchyResult(issue *beadspb.Issue, result HierarchyMutationResult, parentSpecified bool) {
	if issue == nil {
		return
	}
	if parentSpecified {
		issue.Epic = result.ParentTaskID
	}
	if result.DisplayReservation == nil {
		return
	}
	if issue.Metadata == nil {
		issue.Metadata = &beadspb.Metadata{}
	}
	if issue.Metadata.Custom == nil {
		issue.Metadata.Custom = map[string]string{}
	}
	issue.Metadata.Custom[protocol.DisplayAliasMetadataKey] = result.DisplayReservation.Alias
}

func optionalHierarchyString(params map[string]any, name string) (string, error) {
	value, present := params[name]
	if !present {
		return "", nil
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) != text {
		return "", fmt.Errorf("%s must be a canonical string", name)
	}
	return text, nil
}

func optionalHierarchyBool(params map[string]any, name string) (bool, error) {
	value, present := params[name]
	if !present {
		return false, nil
	}
	result, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return result, nil
}

func hierarchyTaskState(record indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task %s checkpoint: %v", indexstore.ErrIntegrityViolation, record.Key.TaskID, err)
	}
	if checkpoint.Task.ID != record.Key.TaskID || checkpoint.Repository != record.Key.Repository {
		return protocol.TaskStateV3{}, fmt.Errorf("%w: task %s checkpoint identity mismatch", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	return checkpoint.Task, nil
}
