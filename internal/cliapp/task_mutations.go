package cliapp

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/dependency"
)

// Stable CLI operation labels. They are resolved to method names through the
// unified taskfabric registry; nothing here addresses a method directly.
const (
	OpTaskCreate     = "task-create"
	OpTaskUpdate     = "task-update"
	OpTaskClaim      = "task-claim"
	OpTaskClose      = "task-close"
	OpTaskReopen     = "task-reopen"
	OpTaskDefer      = "task-defer"
	OpTaskUndefer    = "task-undefer"
	OpTaskDelete     = "task-delete"
	OpTaskRestore    = "task-restore"
	OpTaskPurge      = "task-purge"
	OpTaskPin        = "task-pin"
	OpTaskUnpin      = "task-unpin"
	OpTaskHook       = "task-hook"
	OpTaskUnhook     = "task-unhook"
	OpTaskSupersede  = "task-supersede"
	OpTaskCommentAdd = "task-comment-add"
	OpTaskNoteAdd    = "task-note-add"
	OpMemoryRemember = "memory-remember"
	OpMemoryForget   = "memory-forget"
	OpMemoryList     = "memory-list"
	OpMemoryRecall   = "memory-recall"
	OpMemoryPrime    = "memory-prime"
)

// EdgeSpec is one dependency edge in the shared, already-normalized form.
type EdgeSpec struct {
	EdgeID   string
	Target   string
	Type     string
	GateMode string
	Metadata map[string]any
}

// NormalizeEdge canonicalizes one edge through the dependency package's own
// target, relation, and gate vocabulary.
//
// Normalization lives here so the native `--add-edge` JSON and the bd
// `dep add` positional form produce byte-identical parameters. The coordinator
// remains authoritative for cycle and policy validation; this only rejects
// shapes that could never be valid.
func NormalizeEdge(spec EdgeSpec) (map[string]any, error) {
	target, err := dependency.NormalizeTarget(strings.TrimSpace(spec.Target))
	if err != nil {
		return nil, Usage("edge_target_invalid", err)
	}
	relationText := strings.TrimSpace(spec.Type)
	if relationText == "" {
		relationText = string(dependency.RelationBlocks)
	}
	relation, err := dependency.NormalizeRelation(relationText)
	if err != nil {
		return nil, Usage("edge_relation_invalid", err)
	}
	gate, err := dependency.NormalizeGateMode(strings.TrimSpace(spec.GateMode))
	if err != nil {
		return nil, Usage("edge_gate_invalid", err)
	}
	edge := map[string]any{"target": target.Canonical, "type": string(relation)}
	if edgeID := strings.TrimSpace(spec.EdgeID); edgeID != "" {
		edge["edge_id"] = edgeID
	}
	if gate != dependency.GateNone {
		edge["gate_mode"] = string(gate)
	}
	if spec.Metadata != nil {
		edge["metadata"] = spec.Metadata
	}
	return edge, nil
}

// DecodeEdgeJSON parses one native `--add-edge` JSON object into an EdgeSpec.
// Unknown fields are rejected so a typo can never be silently ignored.
func DecodeEdgeJSON(value string) (EdgeSpec, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &raw); err != nil || raw == nil {
		return EdgeSpec{}, fmt.Errorf("edge %q must be a JSON object", value)
	}
	for field := range raw {
		switch field {
		case "edge_id", "target", "type", "gate_mode", "metadata":
		default:
			return EdgeSpec{}, fmt.Errorf("unknown edge field %q", field)
		}
	}
	readString := func(field string, required bool) (string, error) {
		encoded, present := raw[field]
		if !present {
			if required {
				return "", fmt.Errorf("edge requires %s", field)
			}
			return "", nil
		}
		var text string
		if err := json.Unmarshal(encoded, &text); err != nil || text != strings.TrimSpace(text) || (required && text == "") {
			return "", fmt.Errorf("edge %s must be a canonical string", field)
		}
		return text, nil
	}
	spec := EdgeSpec{}
	var err error
	if spec.Target, err = readString("target", true); err != nil {
		return EdgeSpec{}, err
	}
	if spec.Type, err = readString("type", true); err != nil {
		return EdgeSpec{}, err
	}
	if spec.GateMode, err = readString("gate_mode", false); err != nil {
		return EdgeSpec{}, err
	}
	if spec.EdgeID, err = readString("edge_id", false); err != nil {
		return EdgeSpec{}, err
	}
	if encoded, present := raw["metadata"]; present {
		var metadata map[string]any
		if err := json.Unmarshal(encoded, &metadata); err != nil || metadata == nil {
			return EdgeSpec{}, fmt.Errorf("edge metadata must be a JSON object")
		}
		spec.Metadata = metadata
	}
	return spec, nil
}

// TaskMutationRequest is the CLI-neutral shape of a coordinated task mutation.
//
// BaseEventID is the revision the mutation is built on. It is mandatory for
// every operation that changes an existing task: without it the coordinator
// cannot detect that another writer moved the task first.
type TaskMutationRequest struct {
	TaskID      string
	BaseEventID string
	Fields      map[string]any
	AddEdges    []map[string]any
	RemoveEdges []string
}

// TaskParams renders the shared parameter map for a task mutation.
func TaskParams(request TaskMutationRequest) (map[string]any, error) {
	taskID := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if taskID == "" {
		return nil, Usage("task_id_required", fmt.Errorf("task ID is required"))
	}
	params := map[string]any{"task_id": taskID}
	if base := strings.TrimSpace(request.BaseEventID); base != "" {
		params["base_event_id"] = base
	}
	for key, value := range request.Fields {
		params[key] = value
	}
	if len(request.AddEdges) > 0 {
		params["add_edges"] = request.AddEdges
	}
	if len(request.RemoveEdges) > 0 {
		params["remove_edge_ids"] = CleanStrings(request.RemoveEdges)
	}
	return params, nil
}

// CommentMutationRequest is one comment or immutable note append.
type CommentMutationRequest struct {
	TaskID      string
	BaseEventID string
	Body        string
	Format      string
	ParentID    string
}

// CommentParams renders the shared parameter map for a comment or note append.
func CommentParams(request CommentMutationRequest) (map[string]any, error) {
	taskID := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if taskID == "" {
		return nil, Usage("task_id_required", fmt.Errorf("task ID is required"))
	}
	if strings.TrimSpace(request.Body) == "" {
		return nil, Usage("comment_body_required", fmt.Errorf("comment body must not be empty"))
	}
	params := map[string]any{"task_id": taskID, "body": request.Body}
	if base := strings.TrimSpace(request.BaseEventID); base != "" {
		params["base_event_id"] = base
	}
	if format := strings.TrimSpace(request.Format); format != "" {
		params["format"] = format
	}
	if parent := strings.TrimSpace(request.ParentID); parent != "" {
		params["parent_id"] = parent
	}
	return params, nil
}

// MemoryMutationRequest is one durable memory append or tombstone.
type MemoryMutationRequest struct {
	Key      string
	Body     string
	Labels   []string
	MemoryID string
	Reason   string
}

// RememberParams renders the parameters for a signed memory append.
func RememberParams(request MemoryMutationRequest) (map[string]any, error) {
	if strings.TrimSpace(request.Body) == "" {
		return nil, Usage("memory_body_required", fmt.Errorf("memory body must not be empty"))
	}
	params := map[string]any{"body": request.Body}
	if key := strings.TrimSpace(request.Key); key != "" {
		params["key"] = key
	}
	if labels := CleanStrings(request.Labels); len(labels) > 0 {
		params["labels"] = labels
	}
	return params, nil
}

// ForgetParams renders the parameters for a causal memory tombstone. Nothing is
// deleted locally: forgetting is itself a signed, replayable operation.
func ForgetParams(request MemoryMutationRequest) (map[string]any, error) {
	memoryID := strings.TrimSpace(request.MemoryID)
	if memoryID == "" {
		return nil, Usage("memory_id_required", fmt.Errorf("a resolved memory ID is required to forget"))
	}
	params := map[string]any{"memory_id": memoryID}
	if key := strings.TrimSpace(request.Key); key != "" {
		params["key"] = key
	}
	if reason := strings.TrimSpace(request.Reason); reason != "" {
		params["reason"] = reason
	}
	return params, nil
}
