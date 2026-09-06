package importbatch

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	// ReversalPlanSchema names the ordered reversal plan envelope.
	ReversalPlanSchema = "nostrig.import-reversal-plan.v1"
	// ReversalReportSchema names the executed reversal report envelope.
	ReversalReportSchema = "nostrig.import-reversal.v1"
)

// ReversalRequest identifies the batch whose signed inverse is derived.
type ReversalRequest struct {
	Repository    string
	BatchID       string
	Policy        string
	PolicyEventID string
}

// Refusal is one item the reversal declines to touch, with the interfering
// third-party events named. A refusal is item-wise: it never blocks the rest
// of the batch and it never silently reverts over someone else's work.
type Refusal struct {
	OriginalEventID     string                          `json:"original_event_id"`
	ResourceKind        string                          `json:"resource_kind"`
	ResourceID          string                          `json:"resource_id"`
	Status              materializer.CompensationStatus `json:"status"`
	Reason              materializer.CompensationReason `json:"reason"`
	InterferingEventIDs []string                        `json:"interfering_event_ids"`
}

// ReversalPlan is the merge-aware revert plan with the batch core's two
// additions: a deterministic execution order in reverse dependency order, and
// item-wise refusals carrying the interfering event IDs.
//
// The embedded plan's per-task bundles and digests are exactly what
// beads.PlanRevert derived and what the coordinator independently verifies;
// only the execution order of the task bundles is imposed here. Reordering is
// digest-neutral: the plan digest covers the sorted record set, not the
// execution order.
type ReversalPlan struct {
	Schema      string           `json:"schema"`
	Plan        beads.RevertPlan `json:"plan"`
	Order       []string         `json:"order"`
	OrderCyclic bool             `json:"order_cyclic,omitempty"`
	Refusals    []Refusal        `json:"refusals"`
}

// ReversalReport wraps the executed revert report with the order it ran in
// and the refusals it honoured.
type ReversalReport struct {
	Schema      string             `json:"schema"`
	Report      beads.RevertReport `json:"report"`
	Order       []string           `json:"order"`
	OrderCyclic bool               `json:"order_cyclic,omitempty"`
	Refusals    []Refusal          `json:"refusals"`
}

// PlanReversal derives the ordered signed inverse of one import batch.
//
// It first derives the merge-aware per-item plan through beads.PlanRevert,
// then re-reads the same authoritative projection to (a) name the interfering
// events behind every refusal and (b) order the task bundles in reverse
// dependency order of the batch's own imported references: a bundle that
// removes a link to another batch task runs before that task's bundle, so
// links disappear before their targets and children before their parents.
// Memory bundles are independent of the task graph and run after it.
//
// Both reads are pinned: a generation change or a per-task plan-digest drift
// between them refuses the whole plan rather than ordering stale bundles.
func PlanReversal(ctx context.Context, store indexstore.Store, request ReversalRequest) (ReversalPlan, error) {
	plan, err := beads.PlanRevert(ctx, store, beads.RevertRequest{Repository: request.Repository, BatchID: request.BatchID,
		Policy: request.Policy, PolicyEventID: request.PolicyEventID})
	if err != nil {
		return ReversalPlan{}, err
	}
	out := ReversalPlan{Schema: ReversalPlanSchema, Plan: plan, Order: []string{}, Refusals: []Refusal{}}
	repository, batchID := strings.TrimSpace(request.Repository), strings.TrimSpace(request.BatchID)

	planned := map[string]beads.PlannedTaskRevert{}
	for _, task := range plan.Tasks {
		planned[task.TaskID] = task
	}
	refused := map[string][]beads.RevertRecord{}
	for _, record := range plan.Records {
		if record.Status == materializer.CompensationConflict || record.Status == materializer.CompensationNonReversible {
			refused[record.OriginalEventID] = append(refused[record.OriginalEventID], record)
		}
	}

	tombstone := map[string]bool{}
	references := map[string]map[string]struct{}{}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found || generation != plan.GenerationToken {
			return fmt.Errorf("authoritative view advanced during reversal planning; retry")
		}
		contributions, err := listContributions(ctx, tx, repository, indexstore.ImportContributionQuery{BatchID: batchID, Limit: 1000})
		if err != nil {
			return err
		}
		byTask := map[string][]indexstore.ImportContributionRecord{}
		taskOf := map[string]string{}
		for _, contribution := range contributions {
			if contribution.Domain == protocol.DomainMemory {
				continue
			}
			byTask[contribution.TaskID] = append(byTask[contribution.TaskID], contribution)
			taskOf[contribution.EventID] = contribution.TaskID
		}
		taskIDs := make([]string, 0, len(byTask))
		for id := range byTask {
			taskIDs = append(taskIDs, id)
		}
		sort.Strings(taskIDs)
		for _, taskID := range taskIDs {
			needsOrder := false
			if _, ok := planned[taskID]; ok {
				needsOrder = true
			}
			needsCitations := false
			for _, contribution := range byTask[taskID] {
				if len(refused[contribution.EventID]) != 0 {
					needsCitations = true
				}
			}
			if !needsOrder && !needsCitations {
				continue
			}
			record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: taskID}, generation)
			if err != nil {
				return err
			}
			if !found || len(record.ReplayBasisJSON) == 0 {
				// The per-item plan already carries the honest reason
				// (missing exact basis); there is nothing to order or cite.
				continue
			}
			var basis materializer.ReplayBasis
			if err := json.Unmarshal(record.ReplayBasisJSON, &basis); err != nil {
				return fmt.Errorf("decode task %s replay basis: %w", taskID, err)
			}
			if bundle, ok := planned[taskID]; ok {
				analysis, err := materializer.AnalyzeTaskCompensation(basis, batchID, plan.RevertBatchID)
				if err != nil {
					return err
				}
				if analysis.PlanDigest != bundle.PlanDigest {
					return fmt.Errorf("authoritative view advanced during reversal planning; retry")
				}
				for _, outcome := range analysis.Outcomes {
					if outcome.Status == materializer.CompensationPlanned && outcome.Inverse != nil && outcome.Inverse.Op == protocol.OpDeleteSoft {
						tombstone[taskID] = true
					}
				}
			}
			interference := newInterference(basis, batchID, plan.RevertBatchID)
			for _, contribution := range byTask[taskID] {
				for _, record := range refused[contribution.EventID] {
					out.Refusals = append(out.Refusals, Refusal{OriginalEventID: record.OriginalEventID,
						ResourceKind: record.ResourceKind, ResourceID: record.ResourceID, Status: record.Status, Reason: record.Reason,
						InterferingEventIDs: interference.cite(contribution.EventID, record.Reason)})
				}
			}
			if _, ok := planned[taskID]; ok {
				refs := map[string]struct{}{}
				for _, node := range interference.batchNodes {
					op := node.Context.Operation
					if op.Op != protocol.OpDependencyAdd || op.Edge == nil {
						continue
					}
					for _, endpoint := range []string{op.Edge.Source, op.Edge.Target} {
						if endpoint != "" && endpoint != taskID {
							if _, other := planned[endpoint]; other {
								refs[endpoint] = struct{}{}
							}
						}
					}
				}
				references[taskID] = refs
			}
		}
		return nil
	})
	if err != nil {
		return ReversalPlan{}, err
	}

	orderedTasks, cyclic := orderTaskBundles(plan.Tasks, references, tombstone)
	out.Plan.Tasks = orderedTasks
	out.OrderCyclic = cyclic
	for _, task := range orderedTasks {
		out.Order = append(out.Order, "task/"+task.TaskID)
	}
	for _, memory := range out.Plan.Memories {
		out.Order = append(out.Order, "memory/"+memory.MemoryID)
	}
	sort.Slice(out.Refusals, func(i, j int) bool {
		left, right := out.Refusals[i], out.Refusals[j]
		if left.ResourceKind != right.ResourceKind {
			return left.ResourceKind < right.ResourceKind
		}
		if left.ResourceID != right.ResourceID {
			return left.ResourceID < right.ResourceID
		}
		return left.OriginalEventID < right.OriginalEventID
	})
	return out, nil
}

// ExecuteReversal runs the ordered plan through the shared signed revert path.
// A dry run prepares every bundle — printing the exact signed plan — and
// applies nothing.
func ExecuteReversal(ctx context.Context, plan ReversalPlan, executor beads.RevertExecutor, dryRun bool) (ReversalReport, error) {
	report, err := beads.ExecuteRevert(ctx, plan.Plan, executor, dryRun)
	return ReversalReport{Schema: ReversalReportSchema, Report: report, Order: append([]string(nil), plan.Order...),
		OrderCyclic: plan.OrderCyclic, Refusals: append([]Refusal(nil), plan.Refusals...)}, err
}

// orderTaskBundles arranges the planned task bundles in reverse dependency
// order: bundle A precedes bundle B when the batch gave A an edge referencing
// B. Ties prefer mutation-only bundles over tombstones, then the task ID. A
// reference cycle falls back to that same deterministic order for the cycle's
// members and is reported rather than hidden.
func orderTaskBundles(tasks []beads.PlannedTaskRevert, references map[string]map[string]struct{}, tombstone map[string]bool) ([]beads.PlannedTaskRevert, bool) {
	byID := map[string]beads.PlannedTaskRevert{}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		byID[task.TaskID] = task
		ids = append(ids, task.TaskID)
	}
	sort.Strings(ids)
	indegree := map[string]int{}
	successors := map[string][]string{}
	for _, id := range ids {
		indegree[id] += 0
		for target := range references[id] {
			if _, ok := byID[target]; ok && target != id {
				successors[id] = append(successors[id], target)
				indegree[target]++
			}
		}
	}
	less := func(a, b string) bool {
		if tombstone[a] != tombstone[b] {
			return !tombstone[a]
		}
		return a < b
	}
	available := make([]string, 0, len(ids))
	for _, id := range ids {
		if indegree[id] == 0 {
			available = append(available, id)
		}
	}
	ordered := make([]beads.PlannedTaskRevert, 0, len(ids))
	emitted := map[string]bool{}
	for len(available) != 0 {
		sort.Slice(available, func(i, j int) bool { return less(available[i], available[j]) })
		next := available[0]
		available = available[1:]
		ordered = append(ordered, byID[next])
		emitted[next] = true
		targets := append([]string(nil), successors[next]...)
		sort.Strings(targets)
		for _, target := range targets {
			indegree[target]--
			if indegree[target] == 0 && !emitted[target] {
				available = append(available, target)
			}
		}
	}
	cyclic := false
	if len(ordered) != len(ids) {
		cyclic = true
		remaining := make([]string, 0)
		for _, id := range ids {
			if !emitted[id] {
				remaining = append(remaining, id)
			}
		}
		sort.Slice(remaining, func(i, j int) bool { return less(remaining[i], remaining[j]) })
		for _, id := range remaining {
			ordered = append(ordered, byID[id])
		}
	}
	return ordered, cyclic
}

// interference classifies one task's replay basis against a batch: which
// events are the batch's own, which belong to its reversal, and which are
// third-party work that is not an ancestor of any batch member — the events
// that can make an item unsafe to revert.
type interference struct {
	batchNodes []materializer.ReplayNode
	byEvent    map[string]materializer.ReplayNode
	thirdParty []materializer.ReplayNode
}

func newInterference(basis materializer.ReplayBasis, batchID, revertBatchID string) interference {
	out := interference{byEvent: map[string]materializer.ReplayNode{}}
	ancestors := map[string]map[string]struct{}{}
	parents := map[string][]string{}
	for _, node := range basis.Nodes {
		out.byEvent[node.Context.EventID] = node
		parents[node.Context.EventID] = append([]string(nil), node.Context.Operation.Parents...)
	}
	for id := range parents {
		seen := map[string]struct{}{}
		var visit func(string)
		visit = func(parent string) {
			if _, ok := seen[parent]; ok || parent == id {
				return
			}
			seen[parent] = struct{}{}
			for _, grandparent := range parents[parent] {
				visit(grandparent)
			}
		}
		for _, parent := range parents[id] {
			visit(parent)
		}
		ancestors[id] = seen
	}
	preImport := map[string]struct{}{}
	for _, node := range basis.Nodes {
		imp := node.Context.Operation.Import
		if imp != nil && imp.BatchID == batchID {
			out.batchNodes = append(out.batchNodes, node)
			for ancestor := range ancestors[node.Context.EventID] {
				preImport[ancestor] = struct{}{}
			}
		}
	}
	for _, node := range basis.Nodes {
		imp := node.Context.Operation.Import
		if imp != nil && imp.BatchID == batchID {
			continue
		}
		if imp != nil && imp.BatchID == revertBatchID && imp.Source == materializer.RevertImportSource {
			continue
		}
		if _, before := preImport[node.Context.EventID]; before {
			continue
		}
		out.thirdParty = append(out.thirdParty, node)
	}
	sort.Slice(out.batchNodes, func(i, j int) bool { return out.batchNodes[i].Context.EventID < out.batchNodes[j].Context.EventID })
	sort.Slice(out.thirdParty, func(i, j int) bool { return out.thirdParty[i].Context.EventID < out.thirdParty[j].Context.EventID })
	return out
}

// cite names the third-party events interfering with one refused original.
// It narrows to the original's own field, edge, or comment thread when the
// original is in the basis, and falls back to every third-party event that is
// not pre-import history — naming too much evidence rather than none. A
// refusal that protects the whole created task cites every post-batch edit,
// because any of them is work a tombstone would bury.
func (f interference) cite(originalEventID string, reason materializer.CompensationReason) []string {
	all := make([]string, 0, len(f.thirdParty))
	for _, node := range f.thirdParty {
		all = append(all, node.Context.EventID)
	}
	if reason == materializer.ReasonTaskCreateHasPostBatchEdits {
		return all
	}
	original, ok := f.byEvent[originalEventID]
	if !ok {
		return all
	}
	op := original.Context.Operation
	narrowed := make([]string, 0)
	for _, node := range f.thirdParty {
		other := node.Context.Operation
		switch op.Op {
		case protocol.OpFieldSet, protocol.OpFieldClear, protocol.OpSetAdd:
			if other.Field == op.Field && op.Field != "" {
				narrowed = append(narrowed, node.Context.EventID)
			} else if other.Op == protocol.OpSetRemove && containsString(other.ObservedAdds, originalEventID) {
				narrowed = append(narrowed, node.Context.EventID)
			}
		case protocol.OpDependencyAdd:
			if op.Edge != nil && (other.EdgeID == op.Edge.ID || (other.Edge != nil && other.Edge.ID == op.Edge.ID)) {
				narrowed = append(narrowed, node.Context.EventID)
			}
		case protocol.OpCommentAppend:
			if other.Op != protocol.OpCommentAppend {
				continue
			}
			payload, _, err := protocol.CanonicalCommentAppendPayload(&other)
			if err != nil {
				continue
			}
			commentID := node.Context.EventID
			if payload.Action != protocol.CommentActionCreate {
				commentID = payload.CommentID
			}
			if commentID == originalEventID {
				narrowed = append(narrowed, node.Context.EventID)
			}
		}
	}
	if len(narrowed) == 0 {
		return all
	}
	return narrowed
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
