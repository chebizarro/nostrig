package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const (
	BeadsImportResourceTask    = "task"
	BeadsImportResourceComment = "comment"
	BeadsImportResourceMemory  = "memory"
)

type BeadsImportMutationRequest struct {
	Repository      string                         `json:"repo_addr"`
	Resource        string                         `json:"resource"`
	CommandID       string                         `json:"command_id"`
	GenerationToken string                         `json:"generation_token"`
	At              string                         `json:"at"`
	Policy          string                         `json:"policy"`
	PolicyEventID   string                         `json:"policy_event_id"`
	Import          protocol.ImportMetadata        `json:"import"`
	Desired         *taskmodel.IssueDocument       `json:"desired,omitempty"`
	TaskID          string                         `json:"task_id,omitempty"`
	BaseEventID     string                         `json:"base_event_id,omitempty"`
	Comment         *protocol.CommentAppendPayload `json:"comment,omitempty"`
	OperationEvent  *gonostr.Event                 `json:"operation_event,omitempty"`
}

type plannedCommentImportPreparer interface {
	PrepareCommentMutationFromBundle(context.Context, CommentMutationRequest, *MutationBundle) (*MutationBundle, error)
}

type importPlanCache struct {
	mu        sync.Mutex
	byHandler map[*Handler]map[string]*MutationBundle
	order     map[*Handler][]string
}

var transientImportPlans = importPlanCache{byHandler: map[*Handler]map[string]*MutationBundle{}, order: map[*Handler][]string{}}

func (c *importPlanCache) put(handler *Handler, bundle *MutationBundle) {
	if handler == nil || bundle == nil || bundle.CompatibilityEvent == nil {
		return
	}
	key := bundle.Repository + "\x00" + bundle.CompatibilityEvent.ID.Hex()
	c.mu.Lock()
	defer c.mu.Unlock()
	values := c.byHandler[handler]
	if values == nil {
		values = map[string]*MutationBundle{}
		c.byHandler[handler] = values
	}
	if _, exists := values[key]; !exists {
		c.order[handler] = append(c.order[handler], key)
	}
	values[key] = cloneMutationBundle(bundle)
	for len(c.order[handler]) > 2048 {
		oldest := c.order[handler][0]
		c.order[handler] = c.order[handler][1:]
		delete(values, oldest)
	}
}

func (c *importPlanCache) get(handler *Handler, repository, base string) *MutationBundle {
	key := strings.TrimSpace(repository) + "\x00" + strings.TrimSpace(base)
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneMutationBundle(c.byHandler[handler][key])
}

type BeadsImportMutationPreview struct {
	Resource              string   `json:"resource"`
	CommandID             string   `json:"command_id"`
	EventIDs              []string `json:"event_ids"`
	CheckpointEventID     string   `json:"checkpoint_event_id,omitempty"`
	CompatibilityRevision string   `json:"compatibility_revision,omitempty"`
	ProjectionEventID     string   `json:"projection_event_id,omitempty"`
	Already               bool     `json:"already,omitempty"`
}

func decodeBeadsImportMutation(params map[string]any) (BeadsImportMutationRequest, time.Time, error) {
	body, err := json.Marshal(params)
	if err != nil {
		return BeadsImportMutationRequest{}, time.Time{}, err
	}
	var request BeadsImportMutationRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return BeadsImportMutationRequest{}, time.Time{}, err
	}
	request.Repository = strings.TrimSpace(request.Repository)
	request.Resource = strings.TrimSpace(request.Resource)
	request.CommandID = strings.TrimSpace(request.CommandID)
	if request.Repository == "" || request.CommandID == "" || strings.TrimSpace(request.GenerationToken) == "" || request.Import.BatchID == "" || request.Import.Source == "" || request.Import.SourceID == "" {
		return BeadsImportMutationRequest{}, time.Time{}, fmt.Errorf("repository, command_id, and complete import metadata are required")
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(request.At))
	if err != nil {
		return BeadsImportMutationRequest{}, time.Time{}, fmt.Errorf("invalid import timestamp: %w", err)
	}
	return request, at.UTC(), nil
}

func (h *Handler) prepareBeadsImportMutation(ctx context.Context, params map[string]any, caller string) (*MutationBundle, BeadsImportMutationPreview, MutationKind, error) {
	request, at, err := decodeBeadsImportMutation(params)
	if err != nil {
		return nil, BeadsImportMutationPreview{}, MutationImport, err
	}
	policy := PolicyReference{}
	if h.DualWrite != nil {
		policy = h.DualWrite.PolicyReferences[request.Repository]
	}
	if request.Policy != "" && request.Policy != policy.Coordinate {
		return nil, BeadsImportMutationPreview{}, MutationImport, fmt.Errorf("import policy coordinate does not match configured policy")
	}
	if request.PolicyEventID != "" && request.PolicyEventID != policy.EventID {
		return nil, BeadsImportMutationPreview{}, MutationImport, fmt.Errorf("import policy event ID does not match configured policy")
	}
	metadata := request.Import
	var bundle *MutationBundle
	kind := MutationImport
	switch request.Resource {
	case BeadsImportResourceTask:
		if request.Desired == nil {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("task import desired document is required")
		}
		desired, err := taskmodel.ToProto(request.Desired)
		if err != nil {
			return nil, BeadsImportMutationPreview{}, kind, err
		}
		preparer, ok := h.Ledger.(PreparingLedger)
		if !ok {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("handler ledger does not support task import preparation")
		}
		bundle, err = preparer.PrepareTaskMutation(ctx, TaskMutationRequest{CommandID: request.CommandID, Repository: request.Repository,
			TaskID: desired.Id, ExpectedBaseEventID: request.BaseEventID, At: at, Policy: policy, Import: &metadata},
			func(*TaskRecord) (TaskMutationResult, error) { return TaskMutationResult{Issue: desired}, nil })
		kind = MutationTask
		if err != nil {
			return nil, BeadsImportMutationPreview{}, kind, err
		}
	case BeadsImportResourceComment:
		if request.Comment == nil || request.TaskID == "" || request.BaseEventID == "" {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("comment import task_id, base_event_id, and payload are required")
		}
		preparer, ok := h.Ledger.(CommentPreparingLedger)
		if !ok {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("handler ledger does not support comment import preparation")
		}
		commentRequest := CommentMutationRequest{CommandID: request.CommandID, Repository: request.Repository,
			TaskID: request.TaskID, BaseEventID: request.BaseEventID, At: at, Policy: policy, Payload: *request.Comment, Import: &metadata}
		if base := transientImportPlans.get(h, request.Repository, request.BaseEventID); base != nil {
			if planned, ok := h.Ledger.(plannedCommentImportPreparer); ok {
				bundle, err = planned.PrepareCommentMutationFromBundle(ctx, commentRequest, base)
			} else {
				bundle, err = preparer.PrepareCommentMutation(ctx, commentRequest)
			}
		} else {
			bundle, err = preparer.PrepareCommentMutation(ctx, commentRequest)
		}
		kind = MutationComment
		if err != nil {
			return nil, BeadsImportMutationPreview{}, kind, err
		}
	case BeadsImportResourceMemory:
		if request.OperationEvent == nil {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("memory import operation_event is required")
		}
		preparer := h.MemoryMutations
		if preparer == nil {
			preparer, _ = h.Ledger.(MemoryPreparingLedger)
		}
		if preparer == nil {
			return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("handler does not support memory import preparation")
		}
		bundle, err = preparer.PrepareMemoryMutation(ctx, MemoryMutationRequest{CommandID: request.CommandID, CommandSigner: caller,
			Repository: request.Repository, SignedOperation: *request.OperationEvent, Policy: policy})
		kind = MutationMemory
		if err != nil {
			return nil, BeadsImportMutationPreview{}, kind, err
		}
	default:
		return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("unsupported Beads import resource %q", request.Resource)
	}
	if bundle == nil {
		return nil, BeadsImportMutationPreview{}, kind, fmt.Errorf("Beads import preparation returned no bundle")
	}
	transientImportPlans.put(h, bundle)
	preview := BeadsImportMutationPreview{Resource: request.Resource, CommandID: request.CommandID, Already: bundle.Unchanged,
		CompatibilityRevision: bundle.CompatibilityRevision}
	for _, operation := range bundle.Operations {
		preview.EventIDs = append(preview.EventIDs, operation.Event.ID.Hex())
	}
	if bundle.CheckpointEvent != nil {
		preview.CheckpointEventID = bundle.CheckpointEvent.ID.Hex()
	}
	if bundle.CompatibilityEvent != nil {
		preview.CompatibilityRevision = bundle.CompatibilityEvent.ID.Hex()
	}
	if bundle.EntityEvent != nil {
		preview.ProjectionEventID = bundle.EntityEvent.ID.Hex()
	}
	return bundle, preview, kind, nil
}
