package beads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const InterchangeRevertSchema = "nostrig.import-revert.v1"

func revertBatchID(repository, originalBatchID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(repository) + "\x00" + strings.TrimSpace(originalBatchID)))
	return "rev-" + hex.EncodeToString(digest[:])
}

type RevertRequest struct {
	Repository    string
	BatchID       string
	Policy        string
	PolicyEventID string
}

type RevertRecord struct {
	ResourceKind    string                          `json:"resource_kind"`
	ResourceID      string                          `json:"resource_id"`
	OriginalEventID string                          `json:"original_event_id"`
	Domain          protocol.OperationDomain        `json:"domain"`
	Operation       protocol.OperationName          `json:"operation"`
	Status          materializer.CompensationStatus `json:"status"`
	Reason          materializer.CompensationReason `json:"reason,omitempty"`
	InverseEventIDs []string                        `json:"inverse_event_ids"`
	Message         string                          `json:"message,omitempty"`
}

type PlannedTaskRevert struct {
	Repository       string    `json:"repository"`
	TaskID           string    `json:"task_id"`
	CommandID        string    `json:"command_id"`
	GenerationToken  string    `json:"generation_token"`
	OriginalBatchID  string    `json:"original_batch_id"`
	RevertBatchID    string    `json:"revert_batch_id"`
	BaseEventID      string    `json:"base_event_id"`
	PlanDigest       string    `json:"plan_digest"`
	At               time.Time `json:"at"`
	OriginalEventIDs []string  `json:"original_event_ids"`
}

type PlannedMemoryRevert struct {
	Repository       string                       `json:"repository"`
	MemoryID         string                       `json:"memory_id"`
	CommandID        string                       `json:"command_id"`
	GenerationToken  string                       `json:"generation_token"`
	OriginalBatchID  string                       `json:"original_batch_id"`
	RevertBatchID    string                       `json:"revert_batch_id"`
	OriginalEventID  string                       `json:"original_event_id"`
	ProjectionDigest string                       `json:"projection_digest"`
	PlanDigest       string                       `json:"plan_digest"`
	At               time.Time                    `json:"at"`
	Frontier         []string                     `json:"frontier"`
	Payload          protocol.MemoryAppendPayload `json:"payload"`
}

type RevertPlan struct {
	Repository      string                `json:"repository"`
	OriginalBatchID string                `json:"original_batch_id"`
	RevertBatchID   string                `json:"revert_batch_id"`
	GenerationToken string                `json:"generation_token"`
	Evidence        ExportEvidence        `json:"evidence"`
	Executable      bool                  `json:"executable"`
	PlanDigest      string                `json:"plan_digest"`
	Records         []RevertRecord        `json:"records"`
	Tasks           []PlannedTaskRevert   `json:"tasks"`
	Memories        []PlannedMemoryRevert `json:"memories"`
}

// PlanRevert reads provenance and every affected replay basis in one active
// generation transaction. The index is evidence only; it is never mutated.
func PlanRevert(ctx context.Context, store indexstore.Store, request RevertRequest) (RevertPlan, error) {
	if store == nil {
		return RevertPlan{}, fmt.Errorf("revert index store is unavailable")
	}
	request.Repository, request.BatchID = strings.TrimSpace(request.Repository), strings.TrimSpace(request.BatchID)
	if request.Repository == "" || request.BatchID == "" || strings.TrimSpace(request.Policy) == "" || strings.TrimSpace(request.PolicyEventID) == "" {
		return RevertPlan{}, fmt.Errorf("repository, batch, and policy evidence are required")
	}
	plan := RevertPlan{Repository: request.Repository, OriginalBatchID: request.BatchID,
		RevertBatchID: revertBatchID(request.Repository, request.BatchID), Records: []RevertRecord{}, Tasks: []PlannedTaskRevert{}, Memories: []PlannedMemoryRevert{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository has no active generation", indexstore.ErrRevisionUnavailable)
		}
		generationRecord, found, err := tx.Generation(ctx, request.Repository, generation)
		if err != nil || !found || generationRecord.Status != indexstore.GenerationActive {
			if err == nil {
				err = fmt.Errorf("%w: active generation is unavailable", indexstore.ErrRevisionUnavailable)
			}
			return err
		}
		projection, err := tx.RepositoryProjectionSnapshot(ctx, request.Repository, generation)
		if err != nil {
			return err
		}
		coverage, err := tx.Coverage(ctx, request.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, request.Repository)
		if err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(coverage, gaps)
		evidence := ExportEvidence{ActiveGeneration: generation, CoverageState: state, CoverageReason: reason, Completeness: state}
		for _, task := range projection.Tasks {
			evidence.Completeness = worseCompleteness(evidence.Completeness, task.MaterializerCompleteness)
			evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || task.MissingSeedProvenance
			evidence.PendingCount += task.PendingCount
		}
		for _, memory := range projection.Memories {
			evidence.Completeness = worseCompleteness(evidence.Completeness, memory.Completeness)
			evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || memory.MissingSeedProvenance
			evidence.PendingCount += len(memory.Pending)
		}
		evidence.Authoritative = evidence.CoverageState == indexstore.CompletenessComplete && evidence.Completeness == indexstore.CompletenessComplete && !evidence.MissingSeedProvenance && evidence.PendingCount == 0
		plan.GenerationToken, plan.Evidence, plan.Executable = generation, evidence, evidence.Authoritative

		contributions, err := readBatchContributions(ctx, tx, request.Repository, request.BatchID)
		if err != nil {
			return err
		}
		if len(contributions) == 0 {
			return fmt.Errorf("%w: import batch %s has no accepted contributions", indexstore.ErrRevisionUnavailable, request.BatchID)
		}
		tasks := map[string]indexstore.TaskRecord{}
		for _, task := range projection.Tasks {
			tasks[task.Key.TaskID] = task
		}
		memories := map[string]indexstore.MemoryRecord{}
		for _, memory := range projection.Memories {
			memories[memory.Key.MemoryID] = memory
		}

		byTask := map[string][]indexstore.ImportContributionRecord{}
		var memoryContributions []indexstore.ImportContributionRecord
		for _, contribution := range contributions {
			if contribution.Domain == protocol.DomainMemory {
				memoryContributions = append(memoryContributions, contribution)
			} else {
				byTask[contribution.TaskID] = append(byTask[contribution.TaskID], contribution)
			}
		}
		taskIDs := make([]string, 0, len(byTask))
		for id := range byTask {
			taskIDs = append(taskIDs, id)
		}
		sort.Strings(taskIDs)
		for _, taskID := range taskIDs {
			task, present := tasks[taskID]
			if !present || len(task.ReplayBasisJSON) == 0 || task.MaterializerCompleteness != indexstore.CompletenessComplete || task.MissingSeedProvenance {
				for _, contribution := range byTask[taskID] {
					plan.Records = append(plan.Records, revertRecord(contribution, materializer.CompensationNonReversible, materializer.ReasonMissingExactBasis))
				}
				continue
			}
			var basis materializer.ReplayBasis
			if err := json.Unmarshal(task.ReplayBasisJSON, &basis); err != nil {
				return fmt.Errorf("decode task %s replay basis: %w", taskID, err)
			}
			analysis, err := materializer.AnalyzeTaskCompensation(basis, request.BatchID, plan.RevertBatchID)
			if err != nil {
				return err
			}
			outcomes := map[string]materializer.TaskCompensationOutcome{}
			for _, outcome := range analysis.Outcomes {
				outcomes[outcome.OriginalEventID] = outcome
			}
			plannedIDs := make([]string, 0)
			for _, contribution := range byTask[taskID] {
				outcome, ok := outcomes[contribution.EventID]
				if !ok {
					plan.Records = append(plan.Records, revertRecord(contribution, materializer.CompensationNonReversible, materializer.ReasonMissingExactBasis))
					continue
				}
				record := revertRecord(contribution, outcome.Status, outcome.Reason)
				plan.Records = append(plan.Records, record)
				if outcome.Status == materializer.CompensationPlanned {
					plannedIDs = append(plannedIDs, contribution.EventID)
				}
			}
			if len(plannedIDs) != 0 {
				var checkpoint protocol.TaskCheckpointV3
				if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
					return fmt.Errorf("decode task %s checkpoint: %w", taskID, err)
				}
				at := time.Unix(maxContributionTime(byTask[taskID])+1, 0).UTC()
				plan.Tasks = append(plan.Tasks, PlannedTaskRevert{Repository: request.Repository, TaskID: taskID,
					CommandID: stableImportCommand(request.Repository, plan.RevertBatchID, request.BatchID, "task/"+taskID), GenerationToken: generation,
					OriginalBatchID: request.BatchID, RevertBatchID: plan.RevertBatchID, BaseEventID: checkpoint.CompatibilityRevision,
					PlanDigest: analysis.PlanDigest, At: at, OriginalEventIDs: plannedIDs})
			}
		}

		sort.Slice(memoryContributions, func(i, j int) bool { return memoryContributions[i].EventID < memoryContributions[j].EventID })
		for _, contribution := range memoryContributions {
			if reverted, err := hasRevertContribution(ctx, tx, request.Repository, plan.RevertBatchID, request.BatchID+"/"+contribution.EventID); err != nil {
				return err
			} else if reverted {
				plan.Records = append(plan.Records, revertRecord(contribution, materializer.CompensationSkipped, materializer.ReasonAlreadyReverted))
				continue
			}
			memory, present := memories[contribution.MemoryID]
			if !present {
				plan.Records = append(plan.Records, revertRecord(contribution, materializer.CompensationConflict, materializer.ReasonResourceMissing))
				continue
			}
			analysis, err := analyzeMemoryCompensation(&memory, contribution, request.BatchID)
			if err != nil {
				return err
			}
			plan.Records = append(plan.Records, revertRecord(contribution, analysis.Status, analysis.Reason))
			if analysis.Status != materializer.CompensationPlanned || analysis.InversePayload == nil {
				continue
			}
			at := time.Unix(maxInt64(memory.Snapshot.UpdatedAt, contribution.CreatedAt)+1, 0).UTC()
			plan.Memories = append(plan.Memories, PlannedMemoryRevert{Repository: request.Repository, MemoryID: contribution.MemoryID,
				CommandID: stableImportCommand(request.Repository, plan.RevertBatchID, contribution.EventID, "memory/"+contribution.MemoryID), GenerationToken: generation,
				OriginalBatchID: request.BatchID, RevertBatchID: plan.RevertBatchID, OriginalEventID: contribution.EventID,
				ProjectionDigest: memory.ProjectionDigest, PlanDigest: analysis.PlanDigest, At: at, Frontier: append([]string(nil), memory.Frontier...), Payload: *analysis.InversePayload})
		}
		return nil
	})
	if err != nil {
		return RevertPlan{}, err
	}
	sortRevertRecords(plan.Records)
	plan.PlanDigest = revertPlanDigest(plan)
	return plan, nil
}

func readBatchContributions(ctx context.Context, tx indexstore.ReadTx, repository, batchID string) ([]indexstore.ImportContributionRecord, error) {
	query := indexstore.ImportContributionQuery{BatchID: batchID, Limit: 1000}
	var out []indexstore.ImportContributionRecord
	for {
		page, err := tx.ListImportContributions(ctx, repository, query)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Contributions...)
		if page.NextEventID == "" {
			break
		}
		query.AfterCreatedAt, query.AfterEventID = page.NextCreatedAt, page.NextEventID
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := contributionResource(out[i]), contributionResource(out[j])
		if left != right {
			return left < right
		}
		return out[i].EventID < out[j].EventID
	})
	return out, nil
}

func hasRevertContribution(ctx context.Context, tx indexstore.ReadTx, repository, batchID, sourceID string) (bool, error) {
	query := indexstore.ImportContributionQuery{BatchID: batchID, Source: materializer.RevertImportSource, SourceID: sourceID, Limit: 1}
	page, err := tx.ListImportContributions(ctx, repository, query)
	return len(page.Contributions) != 0, err
}

func revertRecord(value indexstore.ImportContributionRecord, status materializer.CompensationStatus, reason materializer.CompensationReason) RevertRecord {
	kind, id := "task", value.TaskID
	if value.Domain == protocol.DomainComment {
		kind, id = "comment", value.EventID
	}
	if value.Domain == protocol.DomainMemory {
		kind, id = "memory", value.MemoryID
	}
	return RevertRecord{ResourceKind: kind, ResourceID: id, OriginalEventID: value.EventID, Domain: value.Domain,
		Operation: value.Operation, Status: status, Reason: reason, InverseEventIDs: []string{}}
}

func contributionResource(value indexstore.ImportContributionRecord) string {
	if value.Domain == protocol.DomainMemory {
		return "memory\x00" + value.MemoryID
	}
	return "task\x00" + value.TaskID
}

func maxContributionTime(values []indexstore.ImportContributionRecord) int64 {
	var value int64
	for _, candidate := range values {
		value = maxInt64(value, candidate.CreatedAt)
	}
	return value
}

func maxInt64(left, right int64) int64 {
	if right > left {
		return right
	}
	return left
}

type memoryRevertAnalysis struct {
	Status         materializer.CompensationStatus
	Reason         materializer.CompensationReason
	InversePayload *protocol.MemoryAppendPayload
	PlanDigest     string
}

func analyzeMemoryCompensation(record *indexstore.MemoryRecord, contribution indexstore.ImportContributionRecord, originalBatchID string) (memoryRevertAnalysis, error) {
	analysis := memoryRevertAnalysis{}
	finish := func() memoryRevertAnalysis {
		raw, _ := json.Marshal(struct {
			Original string                          `json:"original"`
			Status   materializer.CompensationStatus `json:"status"`
			Reason   materializer.CompensationReason `json:"reason,omitempty"`
			Payload  *protocol.MemoryAppendPayload   `json:"payload,omitempty"`
		}{contribution.EventID, analysis.Status, analysis.Reason, analysis.InversePayload})
		digest := sha256.Sum256(raw)
		analysis.PlanDigest = hex.EncodeToString(digest[:])
		return analysis
	}
	if record == nil {
		analysis.Status, analysis.Reason = materializer.CompensationConflict, materializer.ReasonResourceMissing
		return finish(), nil
	}
	if record.Completeness != indexstore.CompletenessComplete || record.MissingSeedProvenance || len(record.ReplayBasisJSON) == 0 {
		analysis.Status, analysis.Reason = materializer.CompensationNonReversible, materializer.ReasonMissingExactBasis
		return finish(), nil
	}
	if contribution.BatchID != originalBatchID || contribution.MemoryID != record.Key.MemoryID || contribution.Domain != protocol.DomainMemory {
		return memoryRevertAnalysis{}, fmt.Errorf("memory contribution identity disagrees with current resource")
	}
	var basis memoryreducer.ReplayBasis
	if err := json.Unmarshal(record.ReplayBasisJSON, &basis); err != nil {
		return memoryRevertAnalysis{}, fmt.Errorf("decode memory replay basis: %w", err)
	}
	var original *memoryreducer.OperationRecord
	for i := range basis.Operations {
		if basis.Operations[i].EventID == contribution.EventID {
			copy := basis.Operations[i]
			original = &copy
			break
		}
	}
	if original == nil {
		analysis.Status, analysis.Reason = materializer.CompensationNonReversible, materializer.ReasonMissingExactBasis
		return finish(), nil
	}
	if record.Snapshot.WinnerEventID != contribution.EventID {
		analysis.Status, analysis.Reason = materializer.CompensationSkipped, materializer.ReasonAlreadySuperseded
		return finish(), nil
	}
	ancestors := memoryRevertAncestors(basis.Operations)
	prior := make([]memoryreducer.OperationRecord, 0)
	for _, operation := range basis.Operations {
		if _, before := ancestors[contribution.EventID][operation.EventID]; before {
			prior = append(prior, operation)
		}
	}
	previous := memoryRevertWinner(prior, memoryRevertAncestors(prior))
	payload := original.Payload
	if previous == nil || previous.Payload.Action == protocol.MemoryActionForget {
		payload = protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
			MemoryID: original.Payload.MemoryID, Key: original.Payload.Key, Scope: original.Payload.Scope, ScopeRef: original.Payload.ScopeRef, Owner: original.Payload.Owner}
	} else {
		payload = previous.Payload
		payload.Schema = protocol.SchemaMemoryAppendV1
	}
	analysis.Status, analysis.InversePayload = materializer.CompensationPlanned, &payload
	return finish(), nil
}

func memoryRevertAncestors(operations []memoryreducer.OperationRecord) map[string]map[string]struct{} {
	byID := map[string]memoryreducer.OperationRecord{}
	for _, operation := range operations {
		byID[operation.EventID] = operation
	}
	out := map[string]map[string]struct{}{}
	for _, operation := range operations {
		seen := map[string]struct{}{}
		var visit func(string)
		visit = func(id string) {
			if _, ok := seen[id]; ok || id == operation.EventID {
				return
			}
			seen[id] = struct{}{}
			for _, parent := range byID[id].Parents {
				visit(parent)
			}
		}
		for _, parent := range operation.Parents {
			visit(parent)
		}
		out[operation.EventID] = seen
	}
	return out
}

func memoryRevertWinner(operations []memoryreducer.OperationRecord, ancestors map[string]map[string]struct{}) *memoryreducer.OperationRecord {
	if len(operations) == 0 {
		return nil
	}
	frontier := make([]memoryreducer.OperationRecord, 0)
	for _, candidate := range operations {
		dominated := false
		for _, other := range operations {
			if other.EventID != candidate.EventID {
				if _, before := ancestors[other.EventID][candidate.EventID]; before {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			frontier = append(frontier, candidate)
		}
	}
	maxForgets := make([]memoryreducer.OperationRecord, 0)
	for _, candidate := range operations {
		if candidate.Payload.Action != protocol.MemoryActionForget {
			continue
		}
		dominated := false
		for _, other := range operations {
			if other.EventID != candidate.EventID && other.Payload.Action == protocol.MemoryActionForget {
				if _, before := ancestors[other.EventID][candidate.EventID]; before {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			maxForgets = append(maxForgets, candidate)
		}
	}
	less := func(a, b memoryreducer.OperationRecord) bool {
		return a.CreatedAt < b.CreatedAt || a.CreatedAt == b.CreatedAt && a.EventID < b.EventID
	}
	if len(maxForgets) != 0 {
		sort.Slice(maxForgets, func(i, j int) bool { return less(maxForgets[i], maxForgets[j]) })
		forget := maxForgets[len(maxForgets)-1]
		var recreations []memoryreducer.OperationRecord
		for _, candidate := range frontier {
			if candidate.Payload.Action == protocol.MemoryActionRemember {
				if _, descends := ancestors[candidate.EventID][forget.EventID]; descends {
					recreations = append(recreations, candidate)
				}
			}
		}
		if len(recreations) == 0 {
			copy := forget
			return &copy
		}
		sort.Slice(recreations, func(i, j int) bool { return less(recreations[i], recreations[j]) })
		copy := recreations[len(recreations)-1]
		return &copy
	}
	sort.Slice(frontier, func(i, j int) bool { return less(frontier[i], frontier[j]) })
	copy := frontier[len(frontier)-1]
	return &copy
}

func sortRevertRecords(values []RevertRecord) {
	sort.Slice(values, func(i, j int) bool {
		if values[i].ResourceKind != values[j].ResourceKind {
			return values[i].ResourceKind < values[j].ResourceKind
		}
		if values[i].ResourceID != values[j].ResourceID {
			return values[i].ResourceID < values[j].ResourceID
		}
		return values[i].OriginalEventID < values[j].OriginalEventID
	})
}

func revertPlanDigest(plan RevertPlan) string {
	raw, _ := json.Marshal(struct {
		Repository, OriginalBatchID, RevertBatchID, Generation string
		Records                                                []RevertRecord
	}{plan.Repository, plan.OriginalBatchID, plan.RevertBatchID, plan.GenerationToken, plan.Records})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

type RevertCounts struct {
	Original      int `json:"original"`
	Planned       int `json:"planned"`
	Applied       int `json:"applied"`
	Already       int `json:"already_reverted"`
	Skipped       int `json:"skipped"`
	Conflicts     int `json:"conflicts"`
	NonReversible int `json:"non_reversible"`
	Rejected      int `json:"rejected"`
	NotRun        int `json:"not_run"`
	Ambiguous     int `json:"ambiguous"`
}

type RevertReport struct {
	Schema          string         `json:"schema"`
	Repository      string         `json:"repository"`
	OriginalBatchID string         `json:"original_batch_id"`
	RevertBatchID   string         `json:"revert_batch_id"`
	GenerationToken string         `json:"generation_token"`
	PlanDigest      string         `json:"plan_digest"`
	DryRun          bool           `json:"dry_run"`
	Executable      bool           `json:"executable"`
	Evidence        ExportEvidence `json:"evidence"`
	Counts          RevertCounts   `json:"counts"`
	EventIDs        []string       `json:"event_ids"`
	Records         []RevertRecord `json:"records"`
}

type RevertExecutor interface {
	PrepareTaskRevert(context.Context, PlannedTaskRevert) (PreparedImportOperation, error)
	ApplyTaskRevert(context.Context, PlannedTaskRevert) (AppliedImportOperation, error)
	PrepareMemoryRevert(context.Context, PlannedMemoryRevert) (PreparedImportOperation, error)
	ApplyMemoryRevert(context.Context, PlannedMemoryRevert) (AppliedImportOperation, error)
}

func ExecuteRevert(ctx context.Context, plan RevertPlan, executor RevertExecutor, dryRun bool) (RevertReport, error) {
	report := RevertReport{Schema: InterchangeRevertSchema, Repository: plan.Repository, OriginalBatchID: plan.OriginalBatchID,
		RevertBatchID: plan.RevertBatchID, GenerationToken: plan.GenerationToken, PlanDigest: plan.PlanDigest, DryRun: dryRun,
		Executable: plan.Executable, Evidence: plan.Evidence, EventIDs: []string{}, Records: append([]RevertRecord(nil), plan.Records...)}
	recountRevert(&report)
	if !plan.Executable {
		report.Counts.NotRun = report.Counts.Planned
		return report, nil
	}
	if executor == nil {
		return RevertReport{}, fmt.Errorf("revert executor is required")
	}
	type preparedTaskRevert struct {
		plan   PlannedTaskRevert
		result PreparedImportOperation
	}
	type preparedMemoryRevert struct {
		plan   PlannedMemoryRevert
		result PreparedImportOperation
	}
	var tasks []preparedTaskRevert
	var memories []preparedMemoryRevert
	var ambiguous error
	preflightFailed := false
	for _, value := range plan.Tasks {
		prepared, err := executor.PrepareTaskRevert(ctx, value)
		if err != nil {
			preflightFailed = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				ambiguous = err
			} else {
				report.Counts.Rejected++
			}
			markRevertOriginals(&report, value.OriginalEventIDs, materializer.CompensationConflict, revertFailureReason(err), err)
			continue
		}
		tasks = append(tasks, preparedTaskRevert{value, prepared})
		assignInverseIDs(&report, value.OriginalEventIDs, prepared.EventIDs)
		report.EventIDs = append(report.EventIDs, prepared.EventIDs...)
	}
	for _, value := range plan.Memories {
		prepared, err := executor.PrepareMemoryRevert(ctx, value)
		if err != nil {
			preflightFailed = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				ambiguous = err
			} else {
				report.Counts.Rejected++
			}
			markRevertOriginals(&report, []string{value.OriginalEventID}, materializer.CompensationConflict, revertFailureReason(err), err)
			continue
		}
		memories = append(memories, preparedMemoryRevert{value, prepared})
		assignInverseIDs(&report, []string{value.OriginalEventID}, prepared.EventIDs)
		report.EventIDs = append(report.EventIDs, prepared.EventIDs...)
	}
	if preflightFailed {
		report.Executable = false
		report.Counts.NotRun = report.Counts.Planned
		finalizeRevertReport(&report)
		return report, ambiguous
	}
	if dryRun {
		finalizeRevertReport(&report)
		return report, nil
	}
	for _, value := range tasks {
		applied, err := executor.ApplyTaskRevert(ctx, value.plan)
		if err != nil {
			markRevertOriginals(&report, value.plan.OriginalEventIDs, materializer.CompensationConflict, revertFailureReason(err), err)
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				finalizeRevertReport(&report)
				return report, err
			}
			continue
		}
		status := materializer.CompensationPlanned
		if applied.Already {
			status = materializer.CompensationSkipped
		}
		markRevertApplied(&report, value.plan.OriginalEventIDs, status, applied.Already)
		report.EventIDs = append(report.EventIDs, applied.EventIDs...)
	}
	for _, value := range memories {
		applied, err := executor.ApplyMemoryRevert(ctx, value.plan)
		if err != nil {
			markRevertOriginals(&report, []string{value.plan.OriginalEventID}, materializer.CompensationConflict, revertFailureReason(err), err)
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				finalizeRevertReport(&report)
				return report, err
			}
			continue
		}
		status := materializer.CompensationPlanned
		if applied.Already {
			status = materializer.CompensationSkipped
		}
		markRevertApplied(&report, []string{value.plan.OriginalEventID}, status, applied.Already)
		report.EventIDs = append(report.EventIDs, applied.EventIDs...)
	}
	finalizeRevertReport(&report)
	return report, nil
}

func assignInverseIDs(report *RevertReport, originals, eventIDs []string) {
	for index, original := range originals {
		for i := range report.Records {
			if report.Records[i].OriginalEventID == original && index < len(eventIDs) {
				report.Records[i].InverseEventIDs = []string{eventIDs[index]}
			}
		}
	}
}

func revertFailureReason(err error) materializer.CompensationReason {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, string(materializer.ReasonMissingExactBasis)):
		return materializer.ReasonMissingExactBasis
	case strings.Contains(message, string(materializer.ReasonResourceMissing)), strings.Contains(message, "not found"):
		return materializer.ReasonResourceMissing
	case strings.Contains(message, string(materializer.ReasonStaleProjection)), strings.Contains(message, "stale_revert_plan"), strings.Contains(message, "stale_import_base"):
		return materializer.ReasonStaleProjection
	default:
		return materializer.ReasonPolicyRejected
	}
}

func markRevertOriginals(report *RevertReport, originals []string, status materializer.CompensationStatus, reason materializer.CompensationReason, err error) {
	for _, original := range originals {
		for i := range report.Records {
			if report.Records[i].OriginalEventID == original && report.Records[i].Status == materializer.CompensationPlanned {
				report.Records[i].Status, report.Records[i].Reason, report.Records[i].Message = status, reason, err.Error()
			}
		}
	}
}

func markRevertApplied(report *RevertReport, originals []string, status materializer.CompensationStatus, already bool) {
	for _, original := range originals {
		for i := range report.Records {
			if report.Records[i].OriginalEventID == original {
				report.Records[i].Status = status
				if already {
					report.Records[i].Reason = materializer.ReasonAlreadyReverted
				} else {
					report.Records[i].Reason = ""
					report.Records[i].Message = "applied"
				}
			}
		}
	}
}

func recountRevert(report *RevertReport) {
	counts := RevertCounts{Original: len(report.Records)}
	for _, record := range report.Records {
		switch record.Status {
		case materializer.CompensationPlanned:
			if record.Message == "applied" {
				counts.Applied++
			} else {
				counts.Planned++
			}
		case materializer.CompensationSkipped:
			if record.Reason == materializer.ReasonAlreadyReverted {
				counts.Already++
			} else {
				counts.Skipped++
			}
		case materializer.CompensationConflict:
			counts.Conflicts++
		case materializer.CompensationNonReversible:
			counts.NonReversible++
		}
	}
	report.Counts = counts
}

func finalizeRevertReport(report *RevertReport) {
	sort.Strings(report.EventIDs)
	report.EventIDs = uniqueStrings(report.EventIDs)
	sortRevertRecords(report.Records)
	ambiguous, rejected, notRun := report.Counts.Ambiguous, report.Counts.Rejected, report.Counts.NotRun
	recountRevert(report)
	report.Counts.Ambiguous += ambiguous
	report.Counts.Rejected += rejected
	report.Counts.NotRun += notRun
}
