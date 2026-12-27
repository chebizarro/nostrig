package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ExclusionCode is the closed machine-readable readiness reason vocabulary.
type ExclusionCode string

const (
	ReasonRepositoryIncomplete      ExclusionCode = "repository_incomplete"
	ReasonTaskIncomplete            ExclusionCode = "task_incomplete"
	ReasonStructuralContainer       ExclusionCode = "structural_container"
	ReasonStatusNotReady            ExclusionCode = "status_not_ready"
	ReasonArchived                  ExclusionCode = "archived"
	ReasonDeleted                   ExclusionCode = "deleted"
	ReasonExpired                   ExclusionCode = "expired"
	ReasonDeferred                  ExclusionCode = "deferred"
	ReasonPinned                    ExclusionCode = "pinned"
	ReasonHooked                    ExclusionCode = "hooked"
	ReasonPurged                    ExclusionCode = "purged"
	ReasonAssigned                  ExclusionCode = "assigned"
	ReasonClaimConfirmed            ExclusionCode = "claim_confirmed"
	ReasonClaimUnsafeUntilConfirmed ExclusionCode = "claim_unsafe_until_confirmed"
	ReasonClaimEvidenceUnavailable  ExclusionCode = "claim_evidence_unavailable"
	ReasonReviewUnsatisfied         ExclusionCode = "review_unsatisfied"
	ReasonQualityUnsatisfied        ExclusionCode = "quality_unsatisfied"
	ReasonDependencyUnsatisfied     ExclusionCode = "dependency_unsatisfied"
	ReasonTargetMissing             ExclusionCode = "target_missing"
	ReasonTargetDeleted             ExclusionCode = "target_deleted"
	ReasonExternalUnresolved        ExclusionCode = "external_unresolved"
	ReasonGateUnsatisfied           ExclusionCode = "gate_unsatisfied"
	ReasonGateUnresolved            ExclusionCode = "gate_unresolved"
	ReasonAdapterError              ExclusionCode = "adapter_error"
	ReasonPolicyUnresolved          ExclusionCode = "policy_unresolved"
)

// ExclusionReason explains one independent readiness failure.
type ExclusionReason struct {
	Code          ExclusionCode `json:"code"`
	EdgeID        string        `json:"edge_id,omitempty"`
	Relation      Relation      `json:"relation,omitempty"`
	Target        string        `json:"target,omitempty"`
	GateID        string        `json:"gate_id,omitempty"`
	State         string        `json:"state,omitempty"`
	ProofRevision string        `json:"proof_revision,omitempty"`
	Detail        string        `json:"detail,omitempty"`
	Retryable     bool          `json:"retryable"`
}

// ReadyTask is a task admitted by all blocking readiness checks.
type ReadyTask struct {
	TaskID string `json:"task_id"`
}

// ExcludedTask is a task with at least one sorted blocking reason.
type ExcludedTask struct {
	TaskID  string            `json:"task_id"`
	Reasons []ExclusionReason `json:"reasons"`
}

// AdvisoryFinding preserves non-blocking policy findings outside the ready and
// excluded partition.
type AdvisoryFinding struct {
	TaskID  string            `json:"task_id"`
	Reasons []ExclusionReason `json:"reasons"`
}

// ReadinessGap is the stable, time-independent evidence surfaced with a result.
type ReadinessGap struct {
	ID             string                 `json:"id"`
	Relay          string                 `json:"relay"`
	Stream         indexstore.RelayStream `json:"stream"`
	FilterDigest   string                 `json:"filter_digest"`
	Reason         indexstore.ReasonCode  `json:"reason"`
	DetailsJSON    json.RawMessage        `json:"details_json"`
	ScanGeneration string                 `json:"scan_generation"`
}

// ReadinessRequest selects all visible tasks when TaskIDs is empty. At is
// mandatory and is the sole time source for the evaluation.
type ReadinessRequest struct {
	Repository string    `json:"repository"`
	At         time.Time `json:"at"`
	TaskIDs    []string  `json:"task_ids,omitempty"`
	Viewer     string    `json:"viewer,omitempty"`
}

// ReadinessResult is a deterministic partition and its proof coordinates.
type ReadinessResult struct {
	Repository     string                  `json:"repository"`
	GenerationID   string                  `json:"generation_id"`
	SnapshotToken  string                  `json:"snapshot_token"`
	PolicyRevision string                  `json:"policy_revision"`
	EvaluatedAt    time.Time               `json:"evaluated_at"`
	Completeness   indexstore.Completeness `json:"completeness"`
	Ready          []ReadyTask             `json:"ready"`
	Excluded       []ExcludedTask          `json:"excluded"`
	Advisories     []AdvisoryFinding       `json:"advisories"`
	Gaps           []ReadinessGap          `json:"gaps"`
}

// Engine evaluates readiness over one generation-consistent graph and one
// repository dependency policy.
type Engine struct {
	Source        SnapshotSource
	Policies      PolicyProvider
	Claims        ClaimStateProvider
	GateResolvers GateResolverRegistry
}

type taskEvaluation struct {
	blocking []ExclusionReason
	advisory []ExclusionReason
}

type gateGroupKey struct {
	source   string
	relation Relation
	mode     GateMode
	gateID   string
}

type gateGroup struct {
	request  GateRequest
	advisory bool
}

// Evaluate deterministically accounts for every requested or visible task.
func (e *Engine) Evaluate(ctx context.Context, request ReadinessRequest) (ReadinessResult, error) {
	if request.At.IsZero() {
		return ReadinessResult{}, fmt.Errorf("readiness evaluation time is required")
	}
	if e == nil || e.Source == nil {
		return ReadinessResult{}, fmt.Errorf("dependency snapshot source is required")
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || repository != request.Repository {
		return ReadinessResult{}, fmt.Errorf("dependency repository is required in canonical form")
	}
	snapshot, err := e.Source.Load(ctx, repository)
	if err != nil {
		return ReadinessResult{}, err
	}
	return e.evaluateSnapshot(ctx, snapshot, request)
}

// EvaluateSnapshot classifies an already-loaded immutable graph snapshot with
// exactly the semantics of Evaluate, but without loading a second generation.
// Read-only consumers that already hold a proven snapshot use it so grouped
// facts and readiness describe the same repository state; Evaluate remains the
// entry point for callers that do not yet have a snapshot.
func (e *Engine) EvaluateSnapshot(ctx context.Context, snapshot GraphSnapshot, request ReadinessRequest) (ReadinessResult, error) {
	return e.evaluateSnapshot(ctx, snapshot, request)
}

// evaluateSnapshot preserves the public Engine semantics while allowing
// read-only graph consumers to classify a subset of an already-loaded immutable
// snapshot without loading a second generation.
func (e *Engine) evaluateSnapshot(ctx context.Context, snapshot GraphSnapshot, request ReadinessRequest) (ReadinessResult, error) {
	if request.At.IsZero() {
		return ReadinessResult{}, fmt.Errorf("readiness evaluation time is required")
	}
	if e == nil {
		return ReadinessResult{}, fmt.Errorf("dependency engine is required")
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || repository != request.Repository {
		return ReadinessResult{}, fmt.Errorf("dependency repository is required in canonical form")
	}
	if snapshot.Repository != repository {
		return ReadinessResult{}, fmt.Errorf("dependency graph repository %q does not match %q", snapshot.Repository, repository)
	}
	at := request.At.UTC()
	tasks, duplicates := canonicalTasks(snapshot.Tasks)
	selected, err := selectedTaskIDs(request.TaskIDs, tasks)
	if err != nil {
		return ReadinessResult{}, err
	}
	result := ReadinessResult{
		Repository: repository, GenerationID: snapshot.GenerationID, SnapshotToken: snapshot.SnapshotToken,
		EvaluatedAt: at, Completeness: snapshot.Completeness,
		Ready: []ReadyTask{}, Excluded: []ExcludedTask{}, Advisories: []AdvisoryFinding{},
		Gaps: canonicalGaps(snapshot.Gaps),
	}
	evaluations := make(map[string]*taskEvaluation, len(selected))
	for _, taskID := range selected {
		evaluations[taskID] = &taskEvaluation{blocking: []ExclusionReason{}, advisory: []ExclusionReason{}}
	}

	repositoryIncomplete := snapshot.Completeness != indexstore.CompletenessComplete || snapshot.GenerationID == "" || snapshot.SnapshotToken == ""
	if repositoryIncomplete {
		detail := string(snapshot.CompletenessReason)
		if snapshot.GenerationID == "" || snapshot.SnapshotToken == "" {
			detail = "generation or snapshot proof token is unavailable"
		}
		for _, taskID := range selected {
			addBlocking(evaluations, taskID, ExclusionReason{
				Code: ReasonRepositoryIncomplete, State: string(snapshot.Completeness),
				Detail: detail, Retryable: true,
			})
		}
	}
	for _, taskID := range selected {
		task, found := tasks[taskID]
		if !found || duplicates[taskID] {
			addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonTaskIncomplete, Detail: "task is absent or duplicated in the graph snapshot", Retryable: true})
			continue
		}
		if task.Completeness != indexstore.CompletenessComplete || task.MissingSeedProvenance || task.ProjectionRevision == "" || task.FrontierDigest == "" || task.State.ID != task.TaskID {
			addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonTaskIncomplete, State: string(task.Completeness), Detail: "task materialization evidence is incomplete or inconsistent", Retryable: true})
		}
	}

	// Use the same scalar parent relationship as swarm dispatch, but only
	// non-terminal children make an untyped parent a readiness container.
	openParents := make(map[string]bool)
	for _, task := range tasks {
		state := task.State
		if state.ParentID != "" && state.DeletedAt == nil &&
			state.StatusCategory != protocol.StatusCompleted && state.StatusCategory != protocol.StatusCanceled {
			openParents[state.ParentID] = true
		}
	}
	for _, taskID := range selected {
		if protocol.IsEpicIssueType(tasks[taskID].State.IssueType) || openParents[taskID] {
			addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonStructuralContainer, Detail: "an epic or a task with non-terminal children is a container, not a unit of work"})
		}
	}

	policy, policyErr := e.resolvePolicy(ctx, repository)
	if policyErr == nil && snapshot.PolicyRevision != "" && snapshot.PolicyRevision != policy.Revision {
		policyErr = fmt.Errorf("snapshot policy revision %q does not match resolved revision %q", snapshot.PolicyRevision, policy.Revision)
	}
	if policyErr != nil {
		if contextError(policyErr) {
			return ReadinessResult{}, policyErr
		}
		for _, taskID := range selected {
			addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonPolicyUnresolved, Detail: policyErr.Error(), Retryable: true})
		}
	} else {
		result.PolicyRevision = policy.Revision
		for _, taskID := range selected {
			if task, found := tasks[taskID]; found && !duplicates[taskID] {
				evaluateTaskState(task, policy, at, request.Viewer, evaluations[taskID])
			}
		}
		if err := e.evaluateClaims(ctx, snapshot, policy, at, selected, evaluations); err != nil {
			return ReadinessResult{}, err
		}
		groups, err := e.evaluateDependencies(ctx, snapshot, policy, at, tasks, selected, evaluations)
		if err != nil {
			return ReadinessResult{}, err
		}
		if err := e.evaluateGateGroups(ctx, policy, tasks, groups, evaluations); err != nil {
			return ReadinessResult{}, err
		}
	}

	for _, taskID := range selected {
		evaluation := evaluations[taskID]
		evaluation.blocking = canonicalReasons(evaluation.blocking)
		evaluation.advisory = canonicalReasons(evaluation.advisory)
		if len(evaluation.blocking) == 0 {
			result.Ready = append(result.Ready, ReadyTask{TaskID: taskID})
		} else {
			result.Excluded = append(result.Excluded, ExcludedTask{TaskID: taskID, Reasons: evaluation.blocking})
		}
		if len(evaluation.advisory) != 0 {
			result.Advisories = append(result.Advisories, AdvisoryFinding{TaskID: taskID, Reasons: evaluation.advisory})
		}
	}
	return result, nil
}

func (e *Engine) resolvePolicy(ctx context.Context, repository string) (Policy, error) {
	if e.Policies == nil {
		return Policy{}, fmt.Errorf("dependency policy provider is required")
	}
	policy, err := e.Policies.ResolveDependencyPolicy(ctx, repository)
	if err != nil {
		return Policy{}, err
	}
	if policy.Repository != repository {
		return Policy{}, fmt.Errorf("dependency policy repository %q does not match %q", policy.Repository, repository)
	}
	if policy.Revision == "" {
		return Policy{}, fmt.Errorf("dependency policy revision is required")
	}
	if err := ValidatePolicy(policy); err != nil {
		return Policy{}, err
	}
	return policy, nil
}

func evaluateTaskState(task GraphTask, policy Policy, at time.Time, viewer string, evaluation *taskEvaluation) {
	state := task.State
	if !containsStatus(policy.ReadyStatusCategories, state.StatusCategory) {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonStatusNotReady, State: string(state.StatusCategory), Detail: state.Status, Retryable: true})
	}
	if state.ArchivedAt != nil {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonArchived, State: fmt.Sprint(*state.ArchivedAt), Retryable: false})
	}
	purged := strings.EqualFold(strings.TrimSpace(state.Status), "purged")
	if purged {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonPurged, State: state.Status, Retryable: false})
	} else if state.DeletedAt != nil {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonDeleted, State: fmt.Sprint(*state.DeletedAt), Retryable: false})
	}
	if state.ExpiresAt != nil && at.Unix() >= *state.ExpiresAt {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonExpired, State: fmt.Sprint(*state.ExpiresAt), Retryable: false})
	}
	if state.DeferUntil != nil && at.Unix() < *state.DeferUntil {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonDeferred, State: fmt.Sprint(*state.DeferUntil), Retryable: true})
	}
	if state.Pinned {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonPinned, Retryable: true})
	}
	if state.Hooked {
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonHooked, Retryable: true})
	}
	if strings.TrimSpace(state.Assignee) != "" {
		if state.AssigneeSoft && viewer != "" && viewer == state.Assignee {
		} else {
			evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonAssigned, State: state.Assignee, Retryable: true})
		}
	}
	if policy.RequireReviewGate && (state.Review == nil || state.Review.State != "approved") {
		value := "missing"
		if state.Review != nil {
			value = state.Review.State
		}
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonReviewUnsatisfied, State: value, Detail: "accepted states: approved", Retryable: true})
	}
	if policy.RequireQualityGate && (state.QualityGate == nil || state.QualityGate.State != "passed") {
		value := "missing"
		if state.QualityGate != nil {
			value = state.QualityGate.State
		}
		evaluation.blocking = append(evaluation.blocking, ExclusionReason{Code: ReasonQualityUnsatisfied, State: value, Detail: "accepted states: passed", Retryable: true})
	}
}

func (e *Engine) evaluateClaims(ctx context.Context, snapshot GraphSnapshot, policy Policy, at time.Time, selected []string, evaluations map[string]*taskEvaluation) error {
	if e.Claims == nil {
		if policy.RequireClaimResolver {
			for _, taskID := range selected {
				addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonClaimEvidenceUnavailable, Detail: "claim resolver is required but unavailable", Retryable: true})
			}
		}
		return nil
	}
	copy, err := cloneGraphSnapshot(snapshot)
	if err != nil {
		return err
	}
	claims, err := e.Claims.ResolveClaims(ctx, copy, at)
	if err != nil {
		if contextError(err) {
			return err
		}
		for _, taskID := range selected {
			addBlocking(evaluations, taskID, ExclusionReason{Code: ReasonAdapterError, State: "claim", Detail: err.Error(), Retryable: true})
		}
		return nil
	}
	sort.Slice(claims, func(i, j int) bool {
		if claims[i].TaskID != claims[j].TaskID {
			return claims[i].TaskID < claims[j].TaskID
		}
		if claims[i].State != claims[j].State {
			return claims[i].State < claims[j].State
		}
		if claims[i].Worker != claims[j].Worker {
			return claims[i].Worker < claims[j].Worker
		}
		return claims[i].LeaseID < claims[j].LeaseID
	})
	selectedSet := make(map[string]struct{}, len(selected))
	for _, taskID := range selected {
		selectedSet[taskID] = struct{}{}
	}
	for _, claim := range claims {
		if _, ok := selectedSet[claim.TaskID]; !ok {
			continue
		}
		if !claim.State.valid() {
			addBlocking(evaluations, claim.TaskID, ExclusionReason{Code: ReasonAdapterError, State: string(claim.State), Detail: "claim resolver returned an invalid state", Retryable: true})
			continue
		}
		switch {
		case claim.State == ClaimStateUnavailable:
			addBlocking(evaluations, claim.TaskID, ExclusionReason{Code: ReasonClaimEvidenceUnavailable, State: string(claim.State), Detail: claim.Detail, Retryable: true})
		case claim.State == ClaimStateConfirmed && claim.activeAt(at):
			addBlocking(evaluations, claim.TaskID, ExclusionReason{Code: ReasonClaimConfirmed, State: claim.Worker, Detail: claim.ProofRevision, Retryable: true})
		case claim.State == ClaimStateEventual && claim.activeAt(at):
			addBlocking(evaluations, claim.TaskID, ExclusionReason{Code: ReasonClaimUnsafeUntilConfirmed, State: claim.Worker, Detail: claim.ProofRevision, Retryable: true})
		}
	}
	return nil
}

func (e *Engine) evaluateDependencies(ctx context.Context, snapshot GraphSnapshot, policy Policy, at time.Time, tasks map[string]GraphTask, selected []string, evaluations map[string]*taskEvaluation) (map[gateGroupKey]*gateGroup, error) {
	selectedSet := make(map[string]struct{}, len(selected))
	for _, taskID := range selected {
		selectedSet[taskID] = struct{}{}
	}
	edges := append([]GraphEdge(nil), snapshot.Edges...)
	sort.Slice(edges, func(i, j int) bool {
		left, right := edges[i], edges[j]
		if left.SourceTaskID != right.SourceTaskID {
			return left.SourceTaskID < right.SourceTaskID
		}
		if left.Relation != right.Relation {
			return left.Relation < right.Relation
		}
		if left.Dependency.EdgeID != right.Dependency.EdgeID {
			return left.Dependency.EdgeID < right.Dependency.EdgeID
		}
		return left.Dependency.Target < right.Dependency.Target
	})
	groups := make(map[gateGroupKey]*gateGroup)
	for _, edge := range edges {
		if _, ok := selectedSet[edge.SourceTaskID]; !ok {
			continue
		}
		rule, ok := policy.Rule(edge.Relation)
		if !ok {
			addBlocking(evaluations, edge.SourceTaskID, edgeReason(ReasonPolicyUnresolved, edge, "", "relation has no policy rule", true))
			continue
		}
		mode, err := NormalizeGateMode(edge.Dependency.GateMode)
		if err != nil || !gateAllowed(rule, mode) {
			detail := "gate mode is not allowed by the relation policy"
			if err != nil {
				detail = err.Error()
			}
			addFinding(evaluations, edge.SourceTaskID, edgeReason(ReasonPolicyUnresolved, edge, "", detail, true), !rule.AffectsReadiness)
			continue
		}
		if mode == GateNone {
			reason, unresolved, targetErr := e.evaluateTarget(ctx, snapshot, policy, at, tasks, edge)
			if targetErr != nil {
				return nil, targetErr
			}
			if reason.Code != "" {
				advisory := !rule.AffectsReadiness || (unresolved && rule.MissingTargetBehavior == MissingTargetAdvisory)
				addFinding(evaluations, edge.SourceTaskID, reason, advisory)
			}
			continue
		}
		gateID, canonicalMetadata, metadataErr := gateMetadata(mode, edge.Dependency.Metadata)
		if metadataErr != nil {
			addFinding(evaluations, edge.SourceTaskID, edgeReason(ReasonGateUnresolved, edge, gateID, metadataErr.Error(), true), !rule.AffectsReadiness)
			continue
		}
		edge.Dependency.Metadata = canonicalMetadata
		target, targetErr := NormalizeTarget(edge.Dependency.Target)
		if targetErr != nil {
			addFinding(evaluations, edge.SourceTaskID, edgeReason(ReasonGateUnresolved, edge, gateID, targetErr.Error(), true), !rule.AffectsReadiness)
			continue
		}
		key := gateGroupKey{source: edge.SourceTaskID, relation: edge.Relation, mode: mode, gateID: gateID}
		group := groups[key]
		if group == nil {
			group = &gateGroup{advisory: !rule.AffectsReadiness, request: GateRequest{
				Repository: snapshot.Repository, GenerationID: snapshot.GenerationID, SnapshotToken: snapshot.SnapshotToken,
				PolicyRevision: policy.Revision, SourceTaskID: edge.SourceTaskID, Relation: edge.Relation,
				Mode: mode, GateID: gateID, At: at, Targets: []Target{}, Edges: []GraphEdge{},
			}}
			groups[key] = group
		}
		group.request.Targets = append(group.request.Targets, target)
		group.request.Edges = append(group.request.Edges, edge)
	}
	return groups, nil
}

func (e *Engine) evaluateGateGroups(ctx context.Context, policy Policy, tasks map[string]GraphTask, groups map[gateGroupKey]*gateGroup, evaluations map[string]*taskEvaluation) error {
	keys := make([]gateGroupKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].source != keys[j].source {
			return keys[i].source < keys[j].source
		}
		if keys[i].relation != keys[j].relation {
			return keys[i].relation < keys[j].relation
		}
		if keys[i].mode != keys[j].mode {
			return keys[i].mode < keys[j].mode
		}
		return keys[i].gateID < keys[j].gateID
	})
	for _, key := range keys {
		group := groups[key]
		sortGateRequest(&group.request)
		var result GateResult
		var err error
		switch key.mode {
		case GateAllChild, GateAnyChild, GateTimer:
			result, err = builtInGateResult(group.request, tasks, policy.CanceledTargetSatisfies)
		case GateHuman:
			result, err = e.GateResolvers.resolveHumanGate(ctx, group.request)
		case GateCI, GateForge, GateCrossProject:
			resolver, found := e.GateResolvers.resolver(key.mode)
			if !found {
				result = GateResult{State: ResolutionUnresolved, Detail: "gate resolver is not registered"}
			} else {
				result, err = resolver.ResolveGate(ctx, cloneGateRequest(group.request))
				if err != nil && contextError(err) {
					return err
				}
				if err != nil {
					addFinding(evaluations, key.source, groupReason(ReasonAdapterError, group.request, ResolutionUnresolved, err.Error(), true), group.advisory)
					continue
				}
				if !result.State.valid() || (result.State != ResolutionUnresolved && strings.TrimSpace(result.ProofRevision) == "") {
					result = GateResult{State: ResolutionUnresolved, Detail: "gate resolver returned invalid or incomplete proof"}
				}
			}
		}
		if err != nil {
			return err
		}
		switch result.State {
		case ResolutionSatisfied:
		case ResolutionUnsatisfied:
			reason := groupReason(ReasonGateUnsatisfied, group.request, result.State, result.Detail, true)
			reason.ProofRevision = result.ProofRevision
			addFinding(evaluations, key.source, reason, group.advisory)
		default:
			reason := groupReason(ReasonGateUnresolved, group.request, ResolutionUnresolved, result.Detail, true)
			reason.ProofRevision = result.ProofRevision
			addFinding(evaluations, key.source, reason, group.advisory)
		}
	}
	return nil
}

func (e *Engine) evaluateTarget(ctx context.Context, snapshot GraphSnapshot, policy Policy, at time.Time, tasks map[string]GraphTask, edge GraphEdge) (ExclusionReason, bool, error) {
	target, err := NormalizeTarget(edge.Dependency.Target)
	if err != nil {
		return edgeReason(ReasonTargetMissing, edge, "", err.Error(), true), true, nil
	}
	if target.Kind == TargetLocalTask {
		task, found := tasks[target.TaskID]
		if !found {
			return edgeReason(ReasonTargetMissing, edge, "", "local target is absent", true), true, nil
		}
		if task.State.DeletedAt != nil {
			return edgeReason(ReasonTargetDeleted, edge, "", "local target is deleted", true), true, nil
		}
		if task.Completeness != indexstore.CompletenessComplete || task.MissingSeedProvenance {
			return edgeReason(ReasonDependencyUnsatisfied, edge, "", "local target evidence is incomplete", true), false, nil
		}
		if task.State.StatusCategory == protocol.StatusCompleted || (policy.CanceledTargetSatisfies && task.State.StatusCategory == protocol.StatusCanceled) {
			return ExclusionReason{}, false, nil
		}
		return edgeReason(ReasonDependencyUnsatisfied, edge, "", "local target is not complete", true), false, nil
	}
	if e.GateResolvers.ExternalTarget == nil {
		return edgeReason(ReasonExternalUnresolved, edge, "", "external target resolver is not registered", true), true, nil
	}
	resolved, err := e.GateResolvers.ExternalTarget.ResolveTarget(ctx, ExternalTargetRequest{
		Repository: snapshot.Repository, GenerationID: snapshot.GenerationID, SnapshotToken: snapshot.SnapshotToken,
		PolicyRevision: policy.Revision, SourceTaskID: edge.SourceTaskID, Relation: edge.Relation,
		At: at, EdgeID: edge.Dependency.EdgeID, Target: target,
	})
	if err != nil {
		if contextError(err) {
			return ExclusionReason{}, false, err
		}
		return edgeReason(ReasonAdapterError, edge, "", err.Error(), true), true, nil
	}
	if !resolved.State.valid() || (resolved.State != ResolutionUnresolved && strings.TrimSpace(resolved.ProofRevision) == "") {
		return edgeReason(ReasonExternalUnresolved, edge, "", "external resolver returned invalid or incomplete proof", true), true, nil
	}
	switch resolved.State {
	case ResolutionSatisfied:
		return ExclusionReason{}, false, nil
	case ResolutionUnsatisfied:
		return edgeReason(ReasonDependencyUnsatisfied, edge, "", resolved.Detail, true), false, nil
	default:
		return edgeReason(ReasonExternalUnresolved, edge, "", resolved.Detail, true), true, nil
	}
}

func canonicalTasks(input []GraphTask) (map[string]GraphTask, map[string]bool) {
	ordered := append([]GraphTask(nil), input...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].TaskID != ordered[j].TaskID {
			return ordered[i].TaskID < ordered[j].TaskID
		}
		if ordered[i].ProjectionRevision != ordered[j].ProjectionRevision {
			return ordered[i].ProjectionRevision < ordered[j].ProjectionRevision
		}
		return ordered[i].FrontierDigest < ordered[j].FrontierDigest
	})
	tasks := make(map[string]GraphTask, len(ordered))
	duplicates := make(map[string]bool)
	for _, task := range ordered {
		if _, found := tasks[task.TaskID]; found {
			duplicates[task.TaskID] = true
			continue
		}
		tasks[task.TaskID] = task
	}
	return tasks, duplicates
}

func selectedTaskIDs(requested []string, tasks map[string]GraphTask) ([]string, error) {
	set := make(map[string]struct{})
	if len(requested) == 0 {
		for taskID := range tasks {
			set[taskID] = struct{}{}
		}
	} else {
		for _, value := range requested {
			target, err := NormalizeTarget(value)
			if err != nil || target.Kind != TargetLocalTask {
				return nil, fmt.Errorf("invalid readiness task ID %q", value)
			}
			set[target.TaskID] = struct{}{}
		}
	}
	result := make([]string, 0, len(set))
	for taskID := range set {
		result = append(result, taskID)
	}
	sort.Strings(result)
	return result, nil
}

func canonicalGaps(gaps []GraphGap) []ReadinessGap {
	result := make([]ReadinessGap, len(gaps))
	for index, gap := range gaps {
		result[index] = ReadinessGap{ID: gap.ID, Relay: gap.Relay, Stream: gap.Stream, FilterDigest: gap.FilterDigest, Reason: gap.Reason, DetailsJSON: append(json.RawMessage(nil), gap.DetailsJSON...), ScanGeneration: gap.ScanGeneration}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID != result[j].ID {
			return result[i].ID < result[j].ID
		}
		if result[i].Relay != result[j].Relay {
			return result[i].Relay < result[j].Relay
		}
		if result[i].Stream != result[j].Stream {
			return result[i].Stream < result[j].Stream
		}
		if result[i].FilterDigest != result[j].FilterDigest {
			return result[i].FilterDigest < result[j].FilterDigest
		}
		if result[i].Reason != result[j].Reason {
			return result[i].Reason < result[j].Reason
		}
		if string(result[i].DetailsJSON) != string(result[j].DetailsJSON) {
			return string(result[i].DetailsJSON) < string(result[j].DetailsJSON)
		}
		return result[i].ScanGeneration < result[j].ScanGeneration
	})
	return result
}

func cloneGraphSnapshot(snapshot GraphSnapshot) (GraphSnapshot, error) {
	body, err := json.Marshal(snapshot)
	if err != nil {
		return GraphSnapshot{}, fmt.Errorf("clone graph snapshot: %w", err)
	}
	var clone GraphSnapshot
	if err := json.Unmarshal(body, &clone); err != nil {
		return GraphSnapshot{}, fmt.Errorf("clone graph snapshot: %w", err)
	}
	return clone, nil
}

func containsStatus(values []protocol.StatusCategory, value protocol.StatusCategory) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func edgeReason(code ExclusionCode, edge GraphEdge, gateID, detail string, retryable bool) ExclusionReason {
	return ExclusionReason{Code: code, EdgeID: edge.Dependency.EdgeID, Relation: edge.Relation, Target: edge.Dependency.Target, GateID: gateID, Detail: detail, Retryable: retryable}
}

func groupReason(code ExclusionCode, request GateRequest, state ResolutionState, detail string, retryable bool) ExclusionReason {
	edgeID, target := "", ""
	if len(request.Edges) != 0 {
		edgeID = request.Edges[0].Dependency.EdgeID
	}
	if len(request.Targets) != 0 {
		target = request.Targets[0].Canonical
	}
	return ExclusionReason{Code: code, EdgeID: edgeID, Relation: request.Relation, Target: target, GateID: request.GateID, State: string(state), Detail: detail, Retryable: retryable}
}

func addBlocking(evaluations map[string]*taskEvaluation, taskID string, reason ExclusionReason) {
	if evaluation := evaluations[taskID]; evaluation != nil {
		evaluation.blocking = append(evaluation.blocking, reason)
	}
}

func addFinding(evaluations map[string]*taskEvaluation, taskID string, reason ExclusionReason, advisory bool) {
	if evaluation := evaluations[taskID]; evaluation != nil {
		if advisory {
			evaluation.advisory = append(evaluation.advisory, reason)
		} else {
			evaluation.blocking = append(evaluation.blocking, reason)
		}
	}
}

func canonicalReasons(reasons []ExclusionReason) []ExclusionReason {
	sort.Slice(reasons, func(i, j int) bool {
		left, right := reasons[i], reasons[j]
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		if left.EdgeID != right.EdgeID {
			return left.EdgeID < right.EdgeID
		}
		if left.Relation != right.Relation {
			return left.Relation < right.Relation
		}
		if left.Target != right.Target {
			return left.Target < right.Target
		}
		if left.GateID != right.GateID {
			return left.GateID < right.GateID
		}
		if left.State != right.State {
			return left.State < right.State
		}
		if left.ProofRevision != right.ProofRevision {
			return left.ProofRevision < right.ProofRevision
		}
		if left.Detail != right.Detail {
			return left.Detail < right.Detail
		}
		return !left.Retryable && right.Retryable
	})
	out := make([]ExclusionReason, 0, len(reasons))
	for _, reason := range reasons {
		if len(out) == 0 || out[len(out)-1] != reason {
			out = append(out, reason)
		}
	}
	return out
}

func contextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
