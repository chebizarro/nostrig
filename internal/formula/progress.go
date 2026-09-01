package formula

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type MoleculeDerivedState string

const (
	MoleculeStatePreparing MoleculeDerivedState = "preparing"
	MoleculeStateActive    MoleculeDerivedState = "active"
	MoleculeStateComplete  MoleculeDerivedState = "complete"
	MoleculeStateExpired   MoleculeDerivedState = "expired"
	MoleculeStateBurning   MoleculeDerivedState = "burning"
	MoleculeStateBurned    MoleculeDerivedState = "burned"
	MoleculeStatePromoted  MoleculeDerivedState = "promoted"
	MoleculeStatePartial   MoleculeDerivedState = "partial"
	MoleculeStateInvalid   MoleculeDerivedState = "invalid"
)

type MoleculeProgressRequest struct {
	Repository string
	RunID      string
	At         time.Time
}

type MoleculeCounts struct {
	Planned    int `json:"planned"`
	Present    int `json:"present"`
	Incomplete int `json:"incomplete"`
	Unstarted  int `json:"unstarted"`
	Started    int `json:"started"`
	Completed  int `json:"completed"`
	Canceled   int `json:"canceled"`
	Ready      int `json:"ready"`
	Gated      int `json:"gated"`
	Excluded   int `json:"excluded"`
}

type MoleculeStepProgress struct {
	StepKey            string                       `json:"step_key"`
	TaskID             string                       `json:"task_id"`
	Status             string                       `json:"status,omitempty"`
	StatusCategory     protocol.StatusCategory      `json:"status_category,omitempty"`
	ProjectionRevision string                       `json:"projection_revision,omitempty"`
	Ready              bool                         `json:"ready"`
	Exclusions         []dependency.ExclusionReason `json:"exclusions"`
	Advisories         []dependency.ExclusionReason `json:"advisories"`
}

type MoleculeProgressResult struct {
	Schema            string                     `json:"schema"`
	Repository        string                     `json:"repository"`
	GenerationID      string                     `json:"generation_id"`
	SnapshotToken     string                     `json:"snapshot_token"`
	PolicyRevision    string                     `json:"policy_revision"`
	RunEventID        string                     `json:"run_event_id"`
	RunRevision       uint64                     `json:"run_revision"`
	EvaluatedAt       time.Time                  `json:"evaluated_at"`
	Completeness      indexstore.Completeness    `json:"completeness"`
	Gaps              []dependency.ReadinessGap  `json:"gaps"`
	RunID             string                     `json:"run_id"`
	PlanDigest        string                     `json:"plan_digest"`
	DeclaredLifecycle protocol.MoleculeLifecycle `json:"declared_lifecycle"`
	State             MoleculeDerivedState       `json:"state"`
	Counts            MoleculeCounts             `json:"counts"`
	StructuralValid   bool                       `json:"structural_valid"`
	HierarchyDigest   string                     `json:"hierarchy_digest,omitempty"`
	Cycles            []dependency.SwarmCycle    `json:"cycles"`
	Findings          []dependency.SwarmFinding  `json:"findings"`
	MissingTaskIDs    []string                   `json:"missing_task_ids"`
	Steps             []MoleculeStepProgress     `json:"steps"`
}

func (s RunService) Progress(ctx context.Context, request MoleculeProgressRequest) (MoleculeProgressResult, error) {
	if request.At.IsZero() {
		return MoleculeProgressResult{}, fmt.Errorf("molecule progress evaluation time is required")
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		repository = strings.TrimSpace(s.Repository)
	}
	if repository == "" || strings.TrimSpace(request.RunID) == "" {
		return MoleculeProgressResult{}, fmt.Errorf("molecule repository and run ID are required")
	}
	source := s.Evidence
	if source == nil {
		if s.Store == nil || s.Policies == nil {
			return MoleculeProgressResult{}, fmt.Errorf("molecule evidence source is required")
		}
		source = IndexstoreMoleculeEvidenceSource{Store: s.Store, Policies: s.Policies}
	}
	evidence, err := source.Load(ctx, repository, strings.TrimSpace(request.RunID))
	if err != nil {
		return MoleculeProgressResult{}, err
	}
	run := evidence.Run.Run
	if run.Repository != repository || run.RunID != strings.TrimSpace(request.RunID) {
		return MoleculeProgressResult{}, fmt.Errorf("%w: molecule run identity mismatch", indexstore.ErrIntegrityViolation)
	}
	gateResolvers := s.GateResolvers
	gateResolvers.Human = newEvidenceHumanGateProvider(evidence)
	engine := dependency.Engine{Policies: s.Policies, Claims: s.Claims, GateResolvers: gateResolvers}
	taskIDs := make([]string, len(run.Steps))
	for i, step := range run.Steps {
		taskIDs[i] = step.TaskID
	}
	readiness, err := engine.EvaluateSnapshot(ctx, evidence.Snapshot, dependency.ReadinessRequest{Repository: repository, At: request.At.UTC(), TaskIDs: taskIDs})
	if err != nil {
		return MoleculeProgressResult{}, err
	}

	byTask := make(map[string]dependency.GraphTask, len(evidence.Snapshot.Tasks))
	for _, task := range evidence.Snapshot.Tasks {
		byTask[task.TaskID] = task
	}
	ready := map[string]bool{}
	excluded := map[string][]dependency.ExclusionReason{}
	advisories := map[string][]dependency.ExclusionReason{}
	for _, value := range readiness.Ready {
		ready[value.TaskID] = true
	}
	for _, value := range readiness.Excluded {
		excluded[value.TaskID] = value.Reasons
	}
	for _, value := range readiness.Advisories {
		advisories[value.TaskID] = value.Reasons
	}

	result := MoleculeProgressResult{Schema: "nostrig.molecule-progress.v1", Repository: repository,
		GenerationID: readiness.GenerationID, SnapshotToken: readiness.SnapshotToken, PolicyRevision: readiness.PolicyRevision,
		RunEventID: evidence.Run.EventID, RunRevision: evidence.Run.RowRevision, EvaluatedAt: request.At.UTC(),
		Completeness: readiness.Completeness, Gaps: append([]dependency.ReadinessGap{}, readiness.Gaps...), RunID: run.RunID,
		PlanDigest: run.PlanDigest, DeclaredLifecycle: run.Lifecycle, Counts: MoleculeCounts{Planned: len(run.Steps)},
		Cycles: []dependency.SwarmCycle{}, Findings: []dependency.SwarmFinding{}, MissingTaskIDs: []string{}, Steps: []MoleculeStepProgress{}}
	for _, binding := range run.Steps {
		step := MoleculeStepProgress{StepKey: binding.StepKey, TaskID: binding.TaskID, Ready: ready[binding.TaskID],
			Exclusions: append([]dependency.ExclusionReason{}, excluded[binding.TaskID]...), Advisories: append([]dependency.ExclusionReason{}, advisories[binding.TaskID]...)}
		task, present := byTask[binding.TaskID]
		if !present {
			result.MissingTaskIDs = append(result.MissingTaskIDs, binding.TaskID)
		} else {
			result.Counts.Present++
			step.Status, step.StatusCategory, step.ProjectionRevision = task.State.Status, task.State.StatusCategory, task.ProjectionRevision
			if task.Completeness != indexstore.CompletenessComplete || task.MissingSeedProvenance {
				result.Counts.Incomplete++
			}
			switch task.State.StatusCategory {
			case protocol.StatusUnstarted, protocol.StatusBacklog:
				result.Counts.Unstarted++
			case protocol.StatusStarted:
				result.Counts.Started++
			case protocol.StatusCompleted:
				result.Counts.Completed++
			case protocol.StatusCanceled:
				result.Counts.Canceled++
			}
		}
		if step.Ready {
			result.Counts.Ready++
		} else {
			result.Counts.Excluded++
			for _, reason := range step.Exclusions {
				if reason.Code == dependency.ReasonGateUnsatisfied || reason.Code == dependency.ReasonGateUnresolved {
					result.Counts.Gated++
					break
				}
			}
		}
		result.Steps = append(result.Steps, step)
	}
	sort.Strings(result.MissingTaskIDs)
	sort.Slice(result.Steps, func(i, j int) bool { return result.Steps[i].StepKey < result.Steps[j].StepKey })

	if _, rootPresent := byTask[run.RootTaskID]; rootPresent {
		analyzer := dependency.SwarmAnalyzer{Policies: s.Policies, Claims: s.Claims, GateResolvers: gateResolvers}
		report, analyzeErr := analyzer.AnalyzeSnapshot(ctx, evidence.Snapshot, dependency.SwarmRequest{Repository: repository, RootIdentifier: run.RootTaskID, At: request.At.UTC()})
		if analyzeErr == nil {
			result.StructuralValid, result.HierarchyDigest = report.Connected && len(report.Cycles) == 0, report.HierarchyDigest
			result.Cycles, result.Findings = append([]dependency.SwarmCycle{}, report.Cycles...), append([]dependency.SwarmFinding{}, report.Findings...)
		} else {
			result.Findings = append(result.Findings, dependency.SwarmFinding{Code: "analysis_error", TaskID: run.RootTaskID, Detail: analyzeErr.Error()})
		}
	} else {
		result.MissingTaskIDs = append(result.MissingTaskIDs, run.RootTaskID)
		sort.Strings(result.MissingTaskIDs)
	}
	result.State = deriveMoleculeState(ctx, s.Policies, run, result, request.At.UTC())
	return result, nil
}

func deriveMoleculeState(ctx context.Context, policies dependency.PolicyProvider, run protocol.MoleculeRunV1, result MoleculeProgressResult, at time.Time) MoleculeDerivedState {
	switch run.Lifecycle {
	case protocol.MoleculeLifecycleBurning:
		return MoleculeStateBurning
	case protocol.MoleculeLifecycleBurned:
		return MoleculeStateBurned
	case protocol.MoleculeLifecyclePromoted:
		return MoleculeStatePromoted
	}
	if run.Mode == protocol.MoleculeModeWisp && run.ExpiresAt != nil && at.Unix() >= *run.ExpiresAt {
		return MoleculeStateExpired
	}
	if len(result.MissingTaskIDs) != 0 || result.Counts.Incomplete != 0 || result.Completeness != indexstore.CompletenessComplete {
		return MoleculeStatePartial
	}
	if !result.StructuralValid || len(result.Cycles) != 0 {
		return MoleculeStateInvalid
	}
	canceledAccepted := false
	if policies != nil {
		if policy, err := policies.ResolveDependencyPolicy(ctx, run.Repository); err == nil {
			canceledAccepted = policy.CanceledTargetSatisfies
		}
	}
	if result.Counts.Completed+boolCount(canceledAccepted, result.Counts.Canceled) == result.Counts.Planned {
		return MoleculeStateComplete
	}
	if run.Lifecycle == protocol.MoleculeLifecyclePreparing {
		return MoleculeStatePreparing
	}
	return MoleculeStateActive
}

func boolCount(include bool, count int) int {
	if include {
		return count
	}
	return 0
}
