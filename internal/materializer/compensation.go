package materializer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const RevertImportSource = "nostrig.import-revert.v1"

type CompensationStatus string

type CompensationReason string

const (
	CompensationPlanned       CompensationStatus = "planned"
	CompensationSkipped       CompensationStatus = "skipped"
	CompensationConflict      CompensationStatus = "conflict"
	CompensationNonReversible CompensationStatus = "non_reversible"

	ReasonAlreadyReverted              CompensationReason = "already_reverted"
	ReasonAlreadySuperseded            CompensationReason = "already_superseded"
	ReasonPostImportEdit               CompensationReason = "post_import_edit"
	ReasonConcurrentWinner             CompensationReason = "concurrent_winner"
	ReasonMissingExactBasis            CompensationReason = "missing_exact_basis"
	ReasonPermanentDisplayAlias        CompensationReason = "permanent_display_alias"
	ReasonImmutableNote                CompensationReason = "immutable_note"
	ReasonDependencyChanged            CompensationReason = "dependency_changed"
	ReasonTaskCreateHasPostBatchEdits  CompensationReason = "task_create_has_post_batch_edits"
	ReasonResourceMissing              CompensationReason = "resource_missing"
	ReasonPolicyRejected               CompensationReason = "policy_rejected"
	ReasonStaleProjection              CompensationReason = "stale_projection"
	ReasonUnsupportedOriginalOperation CompensationReason = "unsupported_original_operation"
)

type TaskCompensationOutcome struct {
	OriginalEventID string                   `json:"original_event_id"`
	Domain          protocol.OperationDomain `json:"domain"`
	Operation       protocol.OperationName   `json:"operation"`
	Status          CompensationStatus       `json:"status"`
	Reason          CompensationReason       `json:"reason,omitempty"`
	Inverse         *protocol.Operation      `json:"-"`
}

type TaskCompensationAnalysis struct {
	OriginalBatchID string                    `json:"original_batch_id"`
	RevertBatchID   string                    `json:"revert_batch_id"`
	Outcomes        []TaskCompensationOutcome `json:"outcomes"`
	PlanDigest      string                    `json:"plan_digest"`
}

type compensationNode struct {
	context   OperationContext
	ancestors map[string]struct{}
}

type compensationGraph struct {
	nodes map[string]*compensationNode
}

// AnalyzeTaskCompensation derives closed inverse descriptors exclusively from
// the exact replay basis. It performs no signing, publication, or state writes.
func AnalyzeTaskCompensation(basis ReplayBasis, originalBatchID, revertBatchID string) (TaskCompensationAnalysis, error) {
	originalBatchID, revertBatchID = strings.TrimSpace(originalBatchID), strings.TrimSpace(revertBatchID)
	if basis.Version != ReplayBasisVersion || originalBatchID == "" || revertBatchID == "" {
		return TaskCompensationAnalysis{}, fmt.Errorf("exact replay basis and batch identities are required")
	}
	graph := newCompensationGraph(basis)
	batch := make([]*compensationNode, 0)
	for _, node := range graph.nodes {
		if node.context.Operation.Import != nil && node.context.Operation.Import.BatchID == originalBatchID {
			batch = append(batch, node)
		}
	}
	sort.Slice(batch, func(i, j int) bool { return batch[i].context.EventID < batch[j].context.EventID })
	analysis := TaskCompensationAnalysis{OriginalBatchID: originalBatchID, RevertBatchID: revertBatchID, Outcomes: []TaskCompensationOutcome{}}
	if len(batch) == 0 {
		analysis.PlanDigest = compensationDigest(analysis.Outcomes)
		return analysis, nil
	}

	reverted := map[string]bool{}
	for _, node := range graph.nodes {
		imp := node.context.Operation.Import
		if imp == nil || imp.BatchID != revertBatchID || imp.Source != RevertImportSource {
			continue
		}
		prefix := originalBatchID + "/"
		if strings.HasPrefix(imp.SourceID, prefix) {
			reverted[strings.TrimPrefix(imp.SourceID, prefix)] = true
		}
	}

	created, postEdit := graph.batchCreatedTask(batch, originalBatchID, revertBatchID)
	deleteMarker := ""
	if created {
		for _, node := range batch {
			if node.context.Operation.Op == protocol.OpFieldSet && node.context.Operation.Field == "title" {
				deleteMarker = node.context.EventID
				break
			}
		}
	}

	for _, node := range batch {
		op := node.context.Operation
		outcome := TaskCompensationOutcome{OriginalEventID: node.context.EventID, Domain: op.Domain, Operation: op.Op}
		if reverted[node.context.EventID] {
			outcome.Status, outcome.Reason = CompensationSkipped, ReasonAlreadyReverted
			analysis.Outcomes = append(analysis.Outcomes, outcome)
			continue
		}
		if deleteMarker != "" && node.context.EventID == deleteMarker {
			if postEdit {
				outcome.Status, outcome.Reason = CompensationConflict, ReasonTaskCreateHasPostBatchEdits
			} else {
				payload, _ := json.Marshal(DeleteSoftPayload{Reason: "revert import batch " + originalBatchID})
				outcome.Status = CompensationPlanned
				outcome.Inverse = inverseOperation(protocol.OpDeleteSoft, originalBatchID, revertBatchID, node.context.EventID)
				outcome.Inverse.Value = payload
			}
			analysis.Outcomes = append(analysis.Outcomes, outcome)
			continue
		}
		if deleteMarker != "" && !postEdit {
			outcome.Status, outcome.Reason = CompensationSkipped, ReasonAlreadySuperseded
			analysis.Outcomes = append(analysis.Outcomes, outcome)
			continue
		}

		switch op.Op {
		case protocol.OpFieldSet, protocol.OpFieldClear:
			outcome = graph.scalarCompensation(node, originalBatchID, revertBatchID)
		case protocol.OpSetAdd:
			outcome = graph.setAddCompensation(node, originalBatchID, revertBatchID)
		case protocol.OpDependencyAdd:
			outcome = graph.dependencyAddCompensation(node, originalBatchID, revertBatchID)
		case protocol.OpCommentAppend:
			outcome = graph.commentCompensation(node, originalBatchID, revertBatchID)
		default:
			outcome.Status, outcome.Reason = CompensationNonReversible, ReasonUnsupportedOriginalOperation
		}
		analysis.Outcomes = append(analysis.Outcomes, outcome)
	}
	analysis.PlanDigest = compensationDigest(analysis.Outcomes)
	return analysis, nil
}

func newCompensationGraph(basis ReplayBasis) compensationGraph {
	g := compensationGraph{nodes: map[string]*compensationNode{}}
	for _, replay := range basis.Nodes {
		ctx := replay.Context
		ctx.Operation.Parents = append([]string(nil), ctx.Operation.Parents...)
		g.nodes[ctx.EventID] = &compensationNode{context: ctx, ancestors: map[string]struct{}{}}
	}
	for id, node := range g.nodes {
		var visit func(string)
		visit = func(parent string) {
			if _, seen := node.ancestors[parent]; seen || parent == id {
				return
			}
			node.ancestors[parent] = struct{}{}
			if parentNode := g.nodes[parent]; parentNode != nil {
				for _, grandparent := range parentNode.context.Operation.Parents {
					visit(grandparent)
				}
			}
		}
		for _, parent := range node.context.Operation.Parents {
			visit(parent)
		}
	}
	return g
}

func (g compensationGraph) batchCreatedTask(batch []*compensationNode, originalBatchID, revertBatchID string) (bool, bool) {
	batchIDs := map[string]struct{}{}
	for _, node := range batch {
		batchIDs[node.context.EventID] = struct{}{}
	}
	preExisting := false
	postEdit := false
	for id, node := range g.nodes {
		if _, own := batchIDs[id]; own {
			continue
		}
		imp := node.context.Operation.Import
		if imp != nil && imp.BatchID == revertBatchID && imp.Source == RevertImportSource {
			continue
		}
		before := false
		for _, imported := range batch {
			if _, ancestor := imported.ancestors[id]; ancestor {
				before = true
				break
			}
		}
		if before {
			preExisting = true
		} else {
			postEdit = true
		}
	}
	return !preExisting, postEdit
}

func (g compensationGraph) scalarCompensation(node *compensationNode, originalBatchID, revertBatchID string) TaskCompensationOutcome {
	op := node.context.Operation
	out := TaskCompensationOutcome{OriginalEventID: node.context.EventID, Domain: op.Domain, Operation: op.Op}
	candidates := g.maximal(g.matching(func(candidate *compensationNode) bool {
		other := candidate.context.Operation
		return (other.Op == protocol.OpFieldSet || other.Op == protocol.OpFieldClear) && other.Field == op.Field
	}))
	winner := versionWinner(candidates)
	if winner == nil || winner.context.EventID != node.context.EventID {
		out.Status, out.Reason = CompensationSkipped, ReasonAlreadySuperseded
		return out
	}
	if len(candidates) > 1 {
		out.Status, out.Reason = CompensationConflict, ReasonConcurrentWinner
		return out
	}
	var prior []*compensationNode
	for _, candidate := range g.nodes {
		other := candidate.context.Operation
		if other.Op != protocol.OpFieldSet && other.Op != protocol.OpFieldClear || other.Field != op.Field {
			continue
		}
		if _, ancestor := node.ancestors[candidate.context.EventID]; !ancestor {
			continue
		}
		if other.Import != nil && other.Import.BatchID == originalBatchID {
			continue
		}
		prior = append(prior, candidate)
	}
	prior = g.maximal(prior)
	previous := versionWinner(prior)
	if previous == nil && op.Field == "title" {
		out.Status, out.Reason = CompensationNonReversible, ReasonMissingExactBasis
		return out
	}
	inverseName := protocol.OpFieldClear
	var value json.RawMessage
	if previous != nil && previous.context.Operation.Op == protocol.OpFieldSet {
		inverseName, value = protocol.OpFieldSet, append(json.RawMessage(nil), previous.context.Operation.Value...)
	}
	out.Status = CompensationPlanned
	out.Inverse = inverseOperation(inverseName, originalBatchID, revertBatchID, node.context.EventID)
	out.Inverse.Field, out.Inverse.Value = op.Field, value
	return out
}

func (g compensationGraph) setAddCompensation(node *compensationNode, originalBatchID, revertBatchID string) TaskCompensationOutcome {
	op := node.context.Operation
	out := TaskCompensationOutcome{OriginalEventID: node.context.EventID, Domain: op.Domain, Operation: op.Op}
	for _, candidate := range g.nodes {
		other := candidate.context.Operation
		if other.Op == protocol.OpSetRemove && containsString(other.ObservedAdds, node.context.EventID) {
			out.Status, out.Reason = CompensationSkipped, ReasonAlreadySuperseded
			return out
		}
	}
	if op.Field == string(protocol.TaskFieldAliases) {
		var alias string
		_ = json.Unmarshal(op.Value, &alias)
		if alias != "" && g.currentScalarString("metadata/"+protocol.DisplayAliasMetadataKey) == alias {
			out.Status, out.Reason = CompensationNonReversible, ReasonPermanentDisplayAlias
			return out
		}
	}
	out.Status = CompensationPlanned
	out.Inverse = inverseOperation(protocol.OpSetRemove, originalBatchID, revertBatchID, node.context.EventID)
	out.Inverse.Field, out.Inverse.ElementID = op.Field, op.ElementID
	out.Inverse.ObservedAdds = []string{node.context.EventID}
	return out
}

func (g compensationGraph) dependencyAddCompensation(node *compensationNode, originalBatchID, revertBatchID string) TaskCompensationOutcome {
	op := node.context.Operation
	out := TaskCompensationOutcome{OriginalEventID: node.context.EventID, Domain: op.Domain, Operation: op.Op}
	live := make([]*compensationNode, 0)
	for _, candidate := range g.nodes {
		other := candidate.context.Operation
		if other.Op != protocol.OpDependencyAdd || other.Edge == nil || op.Edge == nil || other.Edge.ID != op.Edge.ID {
			continue
		}
		removed := false
		for _, remover := range g.nodes {
			if remover.context.Operation.Op == protocol.OpDependencyRemove && remover.context.Operation.EdgeID == other.Edge.ID {
				if _, causal := remover.ancestors[candidate.context.EventID]; causal {
					removed = true
					break
				}
			}
		}
		if !removed {
			live = append(live, candidate)
		}
	}
	live = g.maximal(live)
	if !containsNode(live, node.context.EventID) {
		out.Status, out.Reason = CompensationSkipped, ReasonAlreadySuperseded
		return out
	}
	if len(live) != 1 {
		out.Status, out.Reason = CompensationConflict, ReasonDependencyChanged
		return out
	}
	out.Status = CompensationPlanned
	out.Inverse = inverseOperation(protocol.OpDependencyRemove, originalBatchID, revertBatchID, node.context.EventID)
	out.Inverse.EdgeID = op.Edge.ID
	return out
}

func (g compensationGraph) commentCompensation(node *compensationNode, originalBatchID, revertBatchID string) TaskCompensationOutcome {
	op := node.context.Operation
	out := TaskCompensationOutcome{OriginalEventID: node.context.EventID, Domain: op.Domain, Operation: op.Op}
	payload, _, err := protocol.CanonicalCommentAppendPayload(&op)
	if err != nil || payload.Action != protocol.CommentActionCreate {
		out.Status, out.Reason = CompensationNonReversible, ReasonUnsupportedOriginalOperation
		return out
	}
	if payload.Mode == protocol.CommentModeNote {
		out.Status, out.Reason = CompensationNonReversible, ReasonImmutableNote
		return out
	}
	commentID := node.context.EventID
	var revisions []*compensationNode
	for _, candidate := range g.nodes {
		other := candidate.context.Operation
		if other.Op != protocol.OpCommentAppend {
			continue
		}
		current, _, parseErr := protocol.CanonicalCommentAppendPayload(&other)
		if parseErr != nil {
			continue
		}
		id := candidate.context.EventID
		if current.Action != protocol.CommentActionCreate {
			id = current.CommentID
		}
		if id == commentID {
			revisions = append(revisions, candidate)
		}
	}
	var content, deletes []*compensationNode
	for _, revision := range revisions {
		value, _, _ := protocol.CanonicalCommentAppendPayload(&revision.context.Operation)
		if value.Action == protocol.CommentActionDelete {
			deletes = append(deletes, revision)
		} else {
			content = append(content, revision)
		}
	}
	if len(deletes) != 0 {
		out.Status, out.Reason = CompensationSkipped, ReasonAlreadySuperseded
		return out
	}
	content = g.maximal(content)
	winner := versionWinner(content)
	if winner == nil || winner.context.EventID != node.context.EventID {
		out.Status, out.Reason = CompensationConflict, ReasonPostImportEdit
		return out
	}
	if len(content) > 1 {
		out.Status, out.Reason = CompensationConflict, ReasonConcurrentWinner
		return out
	}
	deletePayload, _ := json.Marshal(protocol.CommentAppendPayload{Action: protocol.CommentActionDelete, Mode: protocol.CommentModeComment, CommentID: commentID})
	out.Status = CompensationPlanned
	out.Inverse = inverseOperation(protocol.OpCommentAppend, originalBatchID, revertBatchID, node.context.EventID)
	out.Inverse.Value = deletePayload
	out.Inverse.Parents = []string{commentID}
	return out
}

func (g compensationGraph) currentScalarString(field string) string {
	candidates := g.maximal(g.matching(func(candidate *compensationNode) bool {
		op := candidate.context.Operation
		return (op.Op == protocol.OpFieldSet || op.Op == protocol.OpFieldClear) && op.Field == field
	}))
	winner := versionWinner(candidates)
	if winner == nil || winner.context.Operation.Op == protocol.OpFieldClear {
		return ""
	}
	var value string
	_ = json.Unmarshal(winner.context.Operation.Value, &value)
	return value
}

func (g compensationGraph) matching(match func(*compensationNode) bool) []*compensationNode {
	out := make([]*compensationNode, 0)
	for _, node := range g.nodes {
		if match(node) {
			out = append(out, node)
		}
	}
	return out
}

func (g compensationGraph) maximal(values []*compensationNode) []*compensationNode {
	out := make([]*compensationNode, 0, len(values))
	for _, candidate := range values {
		dominated := false
		for _, other := range values {
			if other.context.EventID == candidate.context.EventID {
				continue
			}
			if _, ancestor := other.ancestors[candidate.context.EventID]; ancestor {
				dominated = true
				break
			}
		}
		if !dominated {
			out = append(out, candidate)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].context.EventID < out[j].context.EventID })
	return out
}

func versionWinner(values []*compensationNode) *compensationNode {
	var winner *compensationNode
	for _, candidate := range values {
		if winner == nil || candidate.context.CreatedAt > winner.context.CreatedAt ||
			candidate.context.CreatedAt == winner.context.CreatedAt && candidate.context.EventID > winner.context.EventID {
			winner = candidate
		}
	}
	return winner
}

func inverseOperation(name protocol.OperationName, originalBatchID, revertBatchID, originalEventID string) *protocol.Operation {
	domain, _ := name.Domain()
	return &protocol.Operation{Schema: protocol.SchemaOperationV1, Domain: domain, Op: name,
		Import: &protocol.ImportMetadata{BatchID: revertBatchID, Source: RevertImportSource, SourceID: originalBatchID + "/" + originalEventID}}
}

func compensationDigest(outcomes []TaskCompensationOutcome) string {
	type digestOutcome struct {
		OriginalEventID string                   `json:"original_event_id"`
		Domain          protocol.OperationDomain `json:"domain"`
		Operation       protocol.OperationName   `json:"operation"`
		Status          CompensationStatus       `json:"status"`
		Reason          CompensationReason       `json:"reason,omitempty"`
		Inverse         *protocol.Operation      `json:"inverse,omitempty"`
	}
	values := make([]digestOutcome, len(outcomes))
	for i, outcome := range outcomes {
		values[i] = digestOutcome{outcome.OriginalEventID, outcome.Domain, outcome.Operation, outcome.Status, outcome.Reason, outcome.Inverse}
	}
	raw, _ := json.Marshal(values)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func containsNode(values []*compensationNode, id string) bool {
	for _, value := range values {
		if value.context.EventID == id {
			return true
		}
	}
	return false
}
