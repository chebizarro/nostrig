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
	OpTaskCreate  = "task-create"
	OpTaskUpdate  = "task-update"
	OpTaskClaim   = "task-claim"
	OpTaskClose   = "task-close"
	OpTaskReopen  = "task-reopen"
	OpTaskDefer   = "task-defer"
	OpTaskUndefer = "task-undefer"
	OpTaskDelete  = "task-delete"
	OpTaskRestore = "task-restore"
	OpTaskPurge   = "task-purge"
	// Archive and duplicate have no bd command today. They are named here
	// because they are lifecycle methods that write V3-only state, and the
	// classification table below is a statement about the protocol surface
	// rather than about which subset of it this CLI happens to expose.
	OpTaskArchive    = "task-archive"
	OpTaskUnarchive  = "task-unarchive"
	OpTaskDuplicate  = "task-duplicate"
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
	// Operation is the CLI operation label this request will be submitted as.
	//
	// task/update names the state it writes in its parameters, so
	// WritesV3OnlyFields can classify it from Fields alone. A lifecycle method
	// does not: `bd pin` sends no field at all and still writes the V3-only
	// `pinned` scalar, and `bd defer` sends only `defer_until`, which is not a
	// task/update parameter name. For those the operation itself is the
	// classification, so it has to travel with the request.
	//
	// It is not a parameter. TaskParams never renders it.
	Operation   string
	TaskID      string
	BaseEventID string
	// ExpectedFrontierDigest is the optional strict-V3 base. BaseEventID is
	// normally the V2 compatibility revision, which by contract does not move
	// when a mutation writes only V3-only state -- so two writers holding the
	// same compatibility revision can both write `design` and the later write
	// silently discards the earlier one, with no conflict recorded. Sending
	// this alongside BaseEventID gives a V3-only write the same fail-closed
	// refusal a V2 field write already gets.
	//
	// It is optional in both directions: a V2 client omits it and behaves
	// exactly as before, and a coordinator that receives it checks it.
	// See docs/designs/compatibility-revision-cas-contract.md.
	ExpectedFrontierDigest string
	Fields                 map[string]any
	AddEdges               []map[string]any
	RemoveEdges            []string
}

// v3OnlyTaskUpdateParams is the closed set of task/update parameter names that
// reach V3-only state -- state the V2 projection omits, and therefore state the
// compatibility revision is blind to.
//
// It mirrors the scalar/set tables in taskfabric.richTaskUpdateDelta, which is
// the only path by which a task mutation writes a V3-only field, and the
// V3-only enumeration carried by
// materializer.TestV2CompatibilityRevisionIgnoresV3OnlyState. A parameter added
// to either belongs here; TestV3OnlyTaskUpdateParamsMatchesProtocolDelta pins
// the correspondence.
var v3OnlyTaskUpdateParams = map[string]struct{}{
	"estimate_points": {}, "due_at": {}, "expires_at": {}, "design": {},
	"set_skills": {}, "add_skills": {}, "remove_skills": {},
	"set_spec_ids": {}, "add_spec_ids": {}, "remove_spec_ids": {},
	"set_label_ids": {}, "add_label_ids": {}, "remove_label_ids": {},
	"set_intake_refs": {}, "add_intake_refs": {}, "remove_intake_refs": {},
	// team_id is V3-only state but is not a task/update parameter -- it is set
	// at creation and through triage acceptance -- so it is deliberately absent
	// rather than listed and never matched.
	"workflow_state_id": {},
	// clear_fields clears exactly the scalar surface above, so a clear is as
	// much a V3-only write as a set.
	"clear_fields": {},
	// Typed edges and edge removals are dependency state the V2 projection
	// does not carry; relay.go pins updated_at across them precisely so they
	// cannot move the compatibility revision.
	"add_edges": {}, "remove_edge_ids": {},
}

// v3OnlyLifecycleOperations is the closed set of lifecycle CLI operations whose
// entire effect lands in V3-only state, so that the compatibility revision does
// not move across them and base_event_id alone cannot refuse a concurrent
// writer (nostrig-675u, extending nostrig-gsg6).
//
// Membership was established by walking each method through the real
// preparation path and comparing the compatibility revision before and after;
// TestLifecycleOperationsThatWriteV3OnlyStateDeclareTheStrictBase pins the set
// against the method registry so the two cannot drift.
//
// Deliberately absent, because each one also moves the projected V2 status and
// therefore moves the compatibility revision with it -- base_event_id already
// refuses their concurrent writer:
//
//	task-undefer, task-reopen  -- move the status out of deferred/closed
//	task-duplicate-merge       -- also closes the task
//	task-purge                 -- also closes and redacts
//
// Also absent, but no longer unprotected: task-supersede writes V3-only state
// on TWO tasks -- `superseded_by` on the primary, a `supersedes` edge on the
// replacement -- under two separate bases (base_event_id and
// replacement_base_event_id) through the grouped dual-write path. One digest
// cannot express two frontiers, so nostrig-jarc gave it its own PAIR of tokens,
// expected_primary_frontier_digest and expected_replacement_frontier_digest,
// rendered by SupersedeParams and refused as a pair on both sides.
//
// It stays out of THIS table because this table selects the single-task
// spelling `expected_frontier_digest`, which task/supersede does not declare:
// a membership here would make WritesV3OnlyFields render a parameter the method
// rejects, turning a protected supersede into a hard failure. The classification
// it encodes is asserted directly by the supersede tests instead.
var v3OnlyLifecycleOperations = map[string]struct{}{
	// defer_until is V3-only. Deferring an already-deferred task moves nothing
	// the V2 projection carries, and a deadline that loses is destroyed rather
	// than restated -- the one genuinely non-idempotent case in this set.
	OpTaskDefer: {},
	// pinned / hooked are V3-only booleans and these methods write nothing else.
	OpTaskPin: {}, OpTaskUnpin: {}, OpTaskHook: {}, OpTaskUnhook: {},
	// deleted_at, recover_until and archived_at are V3-only tombstone and
	// archival state the V2 projection omits entirely.
	OpTaskDelete: {}, OpTaskRestore: {},
	OpTaskArchive: {}, OpTaskUnarchive: {},
	// duplicate_of is V3-only, and task/duplicate -- unlike task/duplicate-merge
	// -- does not move the status.
	OpTaskDuplicate: {},
}

// WritesV3OnlyFields reports whether a task mutation touches state the
// compatibility revision cannot see, and therefore whether it needs the
// strict-V3 base to be protected against a concurrent writer.
func WritesV3OnlyFields(request TaskMutationRequest) bool {
	if _, only := v3OnlyLifecycleOperations[strings.TrimSpace(request.Operation)]; only {
		return true
	}
	if len(request.AddEdges) > 0 || len(request.RemoveEdges) > 0 {
		return true
	}
	for key := range request.Fields {
		if _, only := v3OnlyTaskUpdateParams[strings.TrimSpace(key)]; only {
			return true
		}
	}
	return false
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
	if digest := strings.TrimSpace(request.ExpectedFrontierDigest); digest != "" {
		params["expected_frontier_digest"] = digest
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

// SupersedeMutationRequest is one supersede: the primary task being superseded
// and the replacement superseding it, each bound to the exact revision the
// caller believed it was linking.
//
// It is separate from TaskMutationRequest because a supersede is the only task
// mutation that binds TWO tasks, and therefore the only one that needs two
// strict-V3 bases. TaskParams renders the single-task spelling
// `expected_frontier_digest`, which task/supersede deliberately does not
// declare -- rendering supersede through it could only ever produce a request
// that protects one task and is refused for naming a parameter the method does
// not have.
type SupersedeMutationRequest struct {
	// TaskID / BaseEventID identify the primary: the task being superseded.
	TaskID      string
	BaseEventID string
	// ReplacementTaskID / ReplacementBaseEventID identify the replacement.
	ReplacementTaskID      string
	ReplacementBaseEventID string
	// ExpectedPrimaryFrontierDigest and ExpectedReplacementFrontierDigest are
	// the optional strict-V3 bases, one per linked task. A supersede writes
	// V3-only state on both sides -- `superseded_by` on the primary and a
	// `supersedes` edge on the replacement -- so the two compatibility
	// revisions above do not move across the halves that matter and cannot
	// refuse a concurrent writer on either side (nostrig-jarc).
	//
	// They are a pair. SupersedeParams refuses to render one without the
	// other, so this client cannot emit the half-protected request that the
	// coordinator would refuse anyway; the operator is told locally instead of
	// after signing.
	ExpectedPrimaryFrontierDigest     string
	ExpectedReplacementFrontierDigest string
}

// SupersedeParams renders the parameter map for task/supersede.
func SupersedeParams(request SupersedeMutationRequest) (map[string]any, error) {
	taskID := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if taskID == "" {
		return nil, Usage("task_id_required", fmt.Errorf("task ID is required"))
	}
	replacementID := strings.TrimPrefix(strings.TrimSpace(request.ReplacementTaskID), "task:")
	if replacementID == "" {
		return nil, Usage("replacement_task_id_required",
			fmt.Errorf("the superseding task ID is required"))
	}
	primary := strings.TrimSpace(request.ExpectedPrimaryFrontierDigest)
	replacement := strings.TrimSpace(request.ExpectedReplacementFrontierDigest)
	if (primary == "") != (replacement == "") {
		return nil, Usage("supersede_frontier_pair_incomplete", fmt.Errorf(
			"supersede links two tasks and its frontier digests are a pair: sending one without "+
				"the other protects one task and leaves the other silently unprotected"))
	}
	params := map[string]any{
		"task_id":             taskID,
		"replacement_task_id": replacementID,
	}
	if base := strings.TrimSpace(request.BaseEventID); base != "" {
		params["base_event_id"] = base
	}
	if base := strings.TrimSpace(request.ReplacementBaseEventID); base != "" {
		params["replacement_base_event_id"] = base
	}
	// Absent is absent: an unknown frontier is omitted rather than sent empty,
	// so a coordinator distinguishing "not cited" from "cited as empty" sees
	// the former. Because the pair rule above already ran, omitting here always
	// omits both.
	if primary != "" {
		params["expected_primary_frontier_digest"] = primary
		params["expected_replacement_frontier_digest"] = replacement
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
