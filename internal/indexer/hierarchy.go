package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskHierarchyNode is the validated application view of one indexed hierarchy node.
type TaskHierarchyNode struct {
	Key                   indexstore.TaskKey   `json:"key"`
	Task                  protocol.TaskStateV3 `json:"task"`
	ProjectionRevision    string               `json:"projection_revision"`
	CompatibilityRevision string               `json:"compatibility_revision"`
	ParentID              string               `json:"parent_id,omitempty"`
	DisplayAlias          string               `json:"display_alias,omitempty"`
	Depth                 int                  `json:"depth"`
	Path                  []string             `json:"path"`
}

type TaskHierarchyResult struct {
	Repository   string                    `json:"repository"`
	GenerationID string                    `json:"generation_id"`
	Root         TaskHierarchyNode         `json:"root"`
	Nodes        []TaskHierarchyNode       `json:"nodes"`
	Proof        indexstore.HierarchyProof `json:"proof"`
	NextCursor   string                    `json:"next_cursor,omitempty"`
	Evidence     TaskReadEvidence          `json:"evidence"`
}

type EpicStatusQuery struct {
	Repository      string `json:"repository"`
	RootTaskID      string `json:"root_task_id"`
	AllowIncomplete bool   `json:"allow_incomplete,omitempty"`
}

// EpicRollup is deliberately explicit so clients never have to interpret an
// open-ended status-count map.
type EpicRollup struct {
	DirectDescendantCount int      `json:"direct_descendant_count"`
	TotalDescendantCount  int      `json:"total_descendant_count"`
	UnstartedCount        int      `json:"unstarted_count"`
	StartedCount          int      `json:"started_count"`
	CompletedCount        int      `json:"completed_count"`
	CanceledCount         int      `json:"canceled_count"`
	DeletedCount          int      `json:"deleted_count"`
	ArchivedCount         int      `json:"archived_count"`
	ActionableDenominator int      `json:"actionable_denominator"`
	CompletedNumerator    int      `json:"completed_numerator"`
	ProgressPPM           int32    `json:"progress_ppm"`
	MaximumDepth          int      `json:"maximum_depth"`
	BlockingDescendantIDs []string `json:"blocking_descendant_ids"`
}

type EpicStatusResult struct {
	Repository   string                    `json:"repository"`
	GenerationID string                    `json:"generation_id"`
	Root         TaskHierarchyNode         `json:"root"`
	Descendants  []TaskHierarchyNode       `json:"descendants"`
	Rollup       EpicRollup                `json:"rollup"`
	Proof        indexstore.HierarchyProof `json:"proof"`
	Evidence     TaskReadEvidence          `json:"evidence"`
}

type EpicEligibilityCode string

const (
	EligibilityNotEpic                EpicEligibilityCode = "not_epic"
	EligibilityEpicTerminal           EpicEligibilityCode = "epic_terminal"
	EligibilityEpicDeleted            EpicEligibilityCode = "epic_deleted"
	EligibilityEpicArchived           EpicEligibilityCode = "epic_archived"
	EligibilityEmptyEpic              EpicEligibilityCode = "empty_epic"
	EligibilityOpenDescendant         EpicEligibilityCode = "open_descendant"
	EligibilityDeletedDescendant      EpicEligibilityCode = "deleted_descendant"
	EligibilityArchivedDescendant     EpicEligibilityCode = "archived_descendant"
	EligibilityMissingDescendant      EpicEligibilityCode = "missing_descendant"
	EligibilityHierarchyCycle         EpicEligibilityCode = "hierarchy_cycle"
	EligibilityHierarchyDepthExceeded EpicEligibilityCode = "hierarchy_depth_exceeded"
	EligibilityEvidenceIncomplete     EpicEligibilityCode = "evidence_incomplete"
)

type EpicEligibilityReason struct {
	Code      EpicEligibilityCode `json:"code"`
	TaskID    string              `json:"task_id"`
	State     string              `json:"state,omitempty"`
	Retryable bool                `json:"retryable"`
}

type EpicEligibilityQuery struct {
	Repository      string `json:"repository"`
	RootTaskID      string `json:"root_task_id"`
	AllowIncomplete bool   `json:"allow_incomplete,omitempty"`
}

type EpicEligibilityResult struct {
	Repository   string                    `json:"repository"`
	GenerationID string                    `json:"generation_id"`
	Root         TaskHierarchyNode         `json:"root"`
	Rollup       EpicRollup                `json:"rollup"`
	Proof        indexstore.HierarchyProof `json:"proof"`
	Evidence     TaskReadEvidence          `json:"evidence"`
	Eligible     bool                      `json:"eligible"`
	Reasons      []EpicEligibilityReason   `json:"reasons"`
}

// ReadTaskChildren resolves the canonical root and reads one hierarchy page in
// the same active-generation transaction.
func ReadTaskChildren(ctx context.Context, store indexstore.Store, query indexstore.HierarchyQuery) (TaskHierarchyResult, error) {
	if store == nil {
		return TaskHierarchyResult{}, fmt.Errorf("index store is required")
	}
	query.Repository = strings.TrimSpace(query.Repository)
	query.RootTaskID = strings.TrimSpace(query.RootTaskID)
	if query.Repository == "" || query.RootTaskID == "" {
		return TaskHierarchyResult{}, fmt.Errorf("repository and root task identifier are required")
	}
	result := TaskHierarchyResult{Repository: query.Repository, Nodes: []TaskHierarchyNode{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Repository)
		if err != nil {
			return err
		}
		key, found, err := tx.ResolveTaskIdentifier(ctx, generation, query.Repository, query.RootTaskID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, query.RootTaskID)
		}
		query.RootTaskID = key.TaskID
		page, err := tx.Hierarchy(ctx, generation, query)
		if err != nil {
			return err
		}
		root, nodes, err := validateHierarchyPage(ctx, tx, generation, page)
		if err != nil {
			return err
		}
		result.GenerationID, result.Root, result.Nodes = generation, root, nodes
		result.Proof, result.NextCursor = cloneHierarchyProof(page.Proof), page.NextCursor
		result.Evidence, err = taskReadEvidenceWithHierarchy(ctx, tx, query.Repository, generation, nil, &page.Proof)
		return err
	})
	return result, err
}

// ReadEpicStatus returns a complete descendant-tree rollup qualified by
// repository coverage and the hierarchy proof observed in the same snapshot.
func ReadEpicStatus(ctx context.Context, store indexstore.Store, query EpicStatusQuery) (EpicStatusResult, error) {
	if store == nil {
		return EpicStatusResult{}, fmt.Errorf("index store is required")
	}
	query.Repository, query.RootTaskID = strings.TrimSpace(query.Repository), strings.TrimSpace(query.RootTaskID)
	if query.Repository == "" || query.RootTaskID == "" {
		return EpicStatusResult{}, fmt.Errorf("repository and epic task identifier are required")
	}
	result := EpicStatusResult{Repository: query.Repository, Descendants: []TaskHierarchyNode{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, query.Repository)
		if err != nil {
			return err
		}
		key, found, err := tx.ResolveTaskIdentifier(ctx, generation, query.Repository, query.RootTaskID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, query.RootTaskID)
		}
		root, descendants, proof, err := readFullHierarchy(ctx, tx, generation, indexstore.HierarchyQuery{
			Repository: query.Repository, RootTaskID: key.TaskID, Recursive: true, IncludeDeleted: true,
			MaxDepth: indexstore.MaxHierarchyDepth, Limit: 500, AllowIncomplete: query.AllowIncomplete,
		})
		if err != nil {
			return err
		}
		result.GenerationID, result.Root, result.Descendants, result.Proof = generation, root, descendants, proof
		result.Rollup = epicRollup(descendants)
		result.Evidence, err = taskReadEvidenceWithHierarchy(ctx, tx, query.Repository, generation, nil, &proof)
		return err
	})
	return result, err
}

// ReadEpicCloseEligibility evaluates the closed set of hierarchy blockers. It
// never treats allow_incomplete as authority to close; that option only permits
// returning qualified, nonauthoritative evidence to a caller.
func ReadEpicCloseEligibility(ctx context.Context, store indexstore.Store, query EpicEligibilityQuery) (EpicEligibilityResult, error) {
	status, err := ReadEpicStatus(ctx, store, EpicStatusQuery(query))
	if err != nil {
		code := EpicEligibilityCode("")
		switch {
		case errors.Is(err, indexstore.ErrHierarchyCycle):
			code = EligibilityHierarchyCycle
		case errors.Is(err, indexstore.ErrHierarchyDepthLimit):
			code = EligibilityHierarchyDepthExceeded
		}
		if code == "" {
			return EpicEligibilityResult{}, err
		}
		return EpicEligibilityResult{Repository: strings.TrimSpace(query.Repository), Eligible: false, Reasons: []EpicEligibilityReason{{
			Code: code, TaskID: strings.TrimSpace(query.RootTaskID), State: err.Error(), Retryable: false,
		}}}, nil
	}
	result := EpicEligibilityResult{
		Repository: status.Repository, GenerationID: status.GenerationID, Root: status.Root, Rollup: status.Rollup,
		Proof: cloneHierarchyProof(status.Proof), Evidence: cloneTaskReadEvidence(status.Evidence), Reasons: []EpicEligibilityReason{},
	}
	root := status.Root.Task
	rootID := status.Root.Key.TaskID
	if !strings.EqualFold(strings.TrimSpace(root.IssueType), "epic") {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityNotEpic, rootID, root.IssueType, false))
	}
	if root.DeletedAt != nil {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityEpicDeleted, rootID, root.Status, false))
	}
	if root.ArchivedAt != nil {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityEpicArchived, rootID, root.Status, false))
	}
	if root.StatusCategory == protocol.StatusCompleted || root.StatusCategory == protocol.StatusCanceled {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityEpicTerminal, rootID, string(root.StatusCategory), false))
	}
	if len(status.Descendants) == 0 {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityEmptyEpic, rootID, "empty", false))
	}
	for _, node := range status.Descendants {
		task := node.Task
		switch {
		case task.DeletedAt != nil:
			result.Reasons = append(result.Reasons, eligibilityReason(EligibilityDeletedDescendant, node.Key.TaskID, task.Status, false))
		case task.ArchivedAt != nil:
			result.Reasons = append(result.Reasons, eligibilityReason(EligibilityArchivedDescendant, node.Key.TaskID, task.Status, false))
		case task.StatusCategory != protocol.StatusCompleted && task.StatusCategory != protocol.StatusCanceled:
			result.Reasons = append(result.Reasons, eligibilityReason(EligibilityOpenDescendant, node.Key.TaskID, task.Status, true))
		}
	}
	for _, gap := range result.Evidence.OpenGaps {
		if gap.Reason == indexstore.ReasonMissingParent {
			result.Reasons = append(result.Reasons, eligibilityReason(EligibilityMissingDescendant, rootID, gap.ID, true))
		}
	}
	if !result.Evidence.Authoritative {
		state := fmt.Sprintf("coverage=%s completeness=%s", result.Evidence.CoverageState, result.Evidence.Completeness)
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityEvidenceIncomplete, rootID, state, true))
	}
	if result.Proof.Completeness == indexstore.CompletenessBoundedIncomplete {
		result.Reasons = append(result.Reasons, eligibilityReason(EligibilityHierarchyDepthExceeded, rootID, string(result.Proof.Completeness), false))
	}
	sort.Slice(result.Reasons, func(i, j int) bool {
		if result.Reasons[i].Code != result.Reasons[j].Code {
			return result.Reasons[i].Code < result.Reasons[j].Code
		}
		if result.Reasons[i].TaskID != result.Reasons[j].TaskID {
			return result.Reasons[i].TaskID < result.Reasons[j].TaskID
		}
		return result.Reasons[i].State < result.Reasons[j].State
	})
	result.Eligible = len(result.Reasons) == 0
	return result, nil
}

func readFullHierarchy(ctx context.Context, tx indexstore.ReadTx, generation string, query indexstore.HierarchyQuery) (TaskHierarchyNode, []TaskHierarchyNode, indexstore.HierarchyProof, error) {
	var root TaskHierarchyNode
	nodes := make([]TaskHierarchyNode, 0)
	var proof indexstore.HierarchyProof
	for {
		page, err := tx.Hierarchy(ctx, generation, query)
		if err != nil {
			return root, nil, proof, err
		}
		pageRoot, pageNodes, err := validateHierarchyPage(ctx, tx, generation, page)
		if err != nil {
			return root, nil, proof, err
		}
		if len(nodes) == 0 {
			root, proof = pageRoot, cloneHierarchyProof(page.Proof)
		} else if root.Key != pageRoot.Key || proof.HierarchyDigest != page.Proof.HierarchyDigest || proof.TaskCount != page.Proof.TaskCount {
			return root, nil, proof, fmt.Errorf("%w: hierarchy proof changed within one read transaction", indexstore.ErrIntegrityViolation)
		}
		nodes = append(nodes, pageNodes...)
		if page.NextCursor == "" {
			break
		}
		query.Cursor = page.NextCursor
	}
	if uint64(len(nodes)+1) != proof.TaskCount {
		return root, nil, proof, fmt.Errorf("%w: hierarchy proof task count does not match traversal", indexstore.ErrIntegrityViolation)
	}
	if err := validateHierarchyNodes(nodes); err != nil {
		return root, nil, proof, err
	}
	return root, append([]TaskHierarchyNode(nil), nodes...), proof, nil
}

// ValidateHierarchyPage verifies canonical task records, parent links, paths, and aliases
// for one hierarchy page inside the caller's generation transaction.
func ValidateHierarchyPage(ctx context.Context, tx indexstore.ReadTx, generation string, page indexstore.HierarchyPage) (TaskHierarchyNode, []TaskHierarchyNode, error) {
	return validateHierarchyPage(ctx, tx, generation, page)
}

func validateHierarchyPage(ctx context.Context, tx indexstore.ReadTx, generation string, page indexstore.HierarchyPage) (TaskHierarchyNode, []TaskHierarchyNode, error) {
	root, err := hierarchyNodeFromRecord(page.Root, "", 0, []string{page.Root.Key.TaskID}, "")
	if err != nil {
		return TaskHierarchyNode{}, nil, err
	}
	rootDoc, err := indexstore.BuildTaskQueryDocument(page.Root)
	if err != nil {
		return TaskHierarchyNode{}, nil, fmt.Errorf("%w: root query document: %v", indexstore.ErrIntegrityViolation, err)
	}
	root.ParentID, root.DisplayAlias = rootDoc.ParentID, rootDoc.DisplayAlias
	if err := validateFinalAlias(root); err != nil {
		return TaskHierarchyNode{}, nil, err
	}
	nodes := make([]TaskHierarchyNode, 0, len(page.Nodes))
	for _, indexed := range page.Nodes {
		node, err := hierarchyNodeFromRecord(indexed.Task, indexed.ParentID, indexed.Depth, indexed.Path, indexed.DisplayAlias)
		if err != nil {
			return TaskHierarchyNode{}, nil, err
		}
		if len(node.Path) != node.Depth+1 || node.Path[0] != root.Key.TaskID || node.Path[len(node.Path)-1] != node.Key.TaskID ||
			(len(node.Path) > 1 && node.Path[len(node.Path)-2] != node.ParentID) {
			return TaskHierarchyNode{}, nil, fmt.Errorf("%w: malformed hierarchy path for task %s", indexstore.ErrIntegrityViolation, node.Key.TaskID)
		}
		parentRecord, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: node.Key.Repository, TaskID: node.ParentID}, generation)
		if err != nil {
			return TaskHierarchyNode{}, nil, err
		}
		if !found {
			return TaskHierarchyNode{}, nil, fmt.Errorf("%w: hierarchy parent %s is missing", indexstore.ErrHierarchyInvalid, node.ParentID)
		}
		parentState, _, err := decodedCanonicalTask(parentRecord)
		if err != nil {
			return TaskHierarchyNode{}, nil, err
		}
		if !strings.EqualFold(strings.TrimSpace(parentState.IssueType), "epic") {
			return TaskHierarchyNode{}, nil, fmt.Errorf("%w: task %s links to non-epic parent %s", indexstore.ErrIntegrityViolation, node.Key.TaskID, node.ParentID)
		}
		nodes = append(nodes, node)
	}
	if err := validateHierarchyNodes(append([]TaskHierarchyNode{root}, nodes...)); err != nil {
		return TaskHierarchyNode{}, nil, err
	}
	return root, append([]TaskHierarchyNode(nil), nodes...), nil
}

func hierarchyNodeFromRecord(record indexstore.TaskRecord, parentID string, depth int, path []string, displayAlias string) (TaskHierarchyNode, error) {
	state, checkpoint, err := decodedCanonicalTask(record)
	if err != nil {
		return TaskHierarchyNode{}, err
	}
	parentID = strings.TrimSpace(parentID)
	stateParent, legacyParent := strings.TrimSpace(state.ParentID), strings.TrimSpace(state.Epic)
	if stateParent != "" && legacyParent != "" && stateParent != legacyParent {
		return TaskHierarchyNode{}, fmt.Errorf("%w: task %s has conflicting parent representations", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	if stateParent == "" {
		stateParent = legacyParent
	}
	if parentID != "" && stateParent != parentID {
		return TaskHierarchyNode{}, fmt.Errorf("%w: task %s parent projection disagrees with checkpoint", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	if state.Repository != "" && state.Repository != record.Key.Repository {
		return TaskHierarchyNode{}, fmt.Errorf("%w: task %s repository mismatch", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	if !state.StatusCategory.Valid() {
		return TaskHierarchyNode{}, fmt.Errorf("%w: task %s has invalid status category", indexstore.ErrIntegrityViolation, record.Key.TaskID)
	}
	node := TaskHierarchyNode{Key: record.Key, Task: state, ProjectionRevision: record.ProjectionRevision,
		CompatibilityRevision: checkpoint.CompatibilityRevision, ParentID: stateParent, DisplayAlias: strings.TrimSpace(displayAlias),
		Depth: depth, Path: append([]string(nil), path...)}
	if depth != 0 || displayAlias != "" {
		if err := validateFinalAlias(node); err != nil {
			return TaskHierarchyNode{}, err
		}
	}
	return node, nil
}

func decodedCanonicalTask(record indexstore.TaskRecord) (protocol.TaskStateV3, protocol.TaskCheckpointV3, error) {
	canonical, err := canonicalReadTask(record)
	if err != nil {
		return protocol.TaskStateV3{}, protocol.TaskCheckpointV3{}, err
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(canonical.CheckpointJSON, &checkpoint); err != nil {
		return protocol.TaskStateV3{}, protocol.TaskCheckpointV3{}, fmt.Errorf("%w: decode task checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Repository != canonical.Key.Repository || checkpoint.Task.ID != canonical.Key.TaskID {
		return protocol.TaskStateV3{}, protocol.TaskCheckpointV3{}, fmt.Errorf("%w: task checkpoint identity disagrees with projection", indexstore.ErrIntegrityViolation)
	}
	return checkpoint.Task, checkpoint, nil
}

func validateFinalAlias(node TaskHierarchyNode) error {
	marker := ""
	if node.Task.Metadata != nil {
		marker = strings.TrimSpace(node.Task.Metadata[protocol.DisplayAliasMetadataKey])
	}
	if marker != node.DisplayAlias {
		return fmt.Errorf("%w: task %s display alias marker disagrees with projection", indexstore.ErrIntegrityViolation, node.Key.TaskID)
	}
	if marker != "" {
		found := false
		for _, alias := range node.Task.Aliases {
			found = found || strings.TrimSpace(alias) == marker
		}
		if !found {
			return fmt.Errorf("%w: task %s display alias is not an alias member", indexstore.ErrIntegrityViolation, node.Key.TaskID)
		}
	}
	return nil
}

func validateHierarchyNodes(nodes []TaskHierarchyNode) error {
	aliases := make(map[string]string)
	seen := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		if _, duplicate := seen[node.Key.TaskID]; duplicate {
			return fmt.Errorf("%w: task %s appears twice in hierarchy", indexstore.ErrIntegrityViolation, node.Key.TaskID)
		}
		seen[node.Key.TaskID] = struct{}{}
		if node.DisplayAlias == "" {
			continue
		}
		if prior := aliases[node.DisplayAlias]; prior != "" && prior != node.Key.TaskID {
			return fmt.Errorf("%w: duplicate final display alias %s", indexstore.ErrIntegrityViolation, node.DisplayAlias)
		}
		aliases[node.DisplayAlias] = node.Key.TaskID
	}
	return nil
}

func epicRollup(nodes []TaskHierarchyNode) EpicRollup {
	rollup := EpicRollup{BlockingDescendantIDs: []string{}}
	for _, node := range nodes {
		rollup.TotalDescendantCount++
		if node.Depth == 1 {
			rollup.DirectDescendantCount++
		}
		if node.Depth > rollup.MaximumDepth {
			rollup.MaximumDepth = node.Depth
		}
		switch node.Task.StatusCategory {
		case protocol.StatusCompleted:
			rollup.CompletedCount++
		case protocol.StatusCanceled:
			rollup.CanceledCount++
		case protocol.StatusStarted:
			rollup.StartedCount++
		default:
			rollup.UnstartedCount++
		}
		if node.Task.DeletedAt != nil {
			rollup.DeletedCount++
			rollup.BlockingDescendantIDs = append(rollup.BlockingDescendantIDs, node.Key.TaskID)
			continue
		}
		if node.Task.ArchivedAt != nil {
			rollup.ArchivedCount++
			rollup.BlockingDescendantIDs = append(rollup.BlockingDescendantIDs, node.Key.TaskID)
			continue
		}
		switch node.Task.StatusCategory {
		case protocol.StatusCompleted:
			rollup.CompletedNumerator++
			rollup.ActionableDenominator++
		case protocol.StatusCanceled:
		default:
			rollup.ActionableDenominator++
			rollup.BlockingDescendantIDs = append(rollup.BlockingDescendantIDs, node.Key.TaskID)
		}
	}
	sort.Strings(rollup.BlockingDescendantIDs)
	if rollup.ActionableDenominator > 0 {
		rollup.ProgressPPM = int32((int64(rollup.CompletedNumerator) * 1_000_000) / int64(rollup.ActionableDenominator))
	}
	return rollup
}

func eligibilityReason(code EpicEligibilityCode, taskID, state string, retryable bool) EpicEligibilityReason {
	return EpicEligibilityReason{Code: code, TaskID: taskID, State: state, Retryable: retryable}
}

func cloneHierarchyProof(proof indexstore.HierarchyProof) indexstore.HierarchyProof { return proof }

func cloneTaskReadEvidence(input TaskReadEvidence) TaskReadEvidence {
	out := input
	out.CoverageRecords = append([]indexstore.Coverage(nil), input.CoverageRecords...)
	out.OpenGaps = append([]indexstore.CoverageGap(nil), input.OpenGaps...)
	if input.HierarchyProof != nil {
		proof := *input.HierarchyProof
		out.HierarchyProof = &proof
	}
	return out
}
