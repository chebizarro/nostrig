package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type manifestAutomationSnapshot struct {
	config developmentautomation.AutomationConfig
}

func (s manifestAutomationSnapshot) load(ctx context.Context) (developmentautomation.MagicWordSnapshot, error) {
	store, err := indexsqlite.OpenReadOnly(ctx, s.config.LocalIndexPath, indexsqlite.Options{})
	if err != nil {
		return developmentautomation.MagicWordSnapshot{}, err
	}
	defer store.Close()
	now := time.Now().UTC()
	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{Clock: func() time.Time { return now }})
	if err != nil {
		return developmentautomation.MagicWordSnapshot{}, err
	}
	result := developmentautomation.MagicWordSnapshot{Repository: s.config.ManifestRepository, ConfiguredCoordinator: s.config.Coordinator, ConfiguredPrincipal: s.config.AutomationPrincipal, ConfiguredGrantReference: s.config.GrantReference}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, s.config.ManifestRepository)
		if err != nil || !found {
			if err == nil {
				err = errors.New("automation repository has no active local projection")
			}
			return err
		}
		result.Generation = generation
		generationRecord, found, err := tx.Generation(ctx, s.config.ManifestRepository, generation)
		if err != nil || !found {
			if err == nil {
				err = errors.New("active automation generation record is unavailable")
			}
			return err
		}
		result.Complete = generationRecord.Status == indexstore.GenerationActive
		cursor := ""
		for {
			page, err := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{Repository: s.config.ManifestRepository, IncludeDeleted: true, Sort: indexstore.TaskSortTaskID, Direction: indexstore.SortAscending, Limit: 500, Cursor: cursor})
			if err != nil {
				return err
			}
			for _, record := range page.Tasks {
				var checkpoint protocol.TaskCheckpointV3
				if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
					return fmt.Errorf("decode task checkpoint: %w", err)
				}
				alias := certifiedDisplayAlias(checkpoint.Task)
				generic := make([]string, 0, len(checkpoint.Task.Aliases))
				for _, value := range checkpoint.Task.Aliases {
					if value != alias {
						generic = append(generic, value)
					}
				}
				result.Tasks = append(result.Tasks, developmentautomation.TaskPlanningRecord{
					Reference: developmentautomation.TaskReference{CanonicalTaskID: checkpoint.Task.ID, CertifiedAlias: alias, GenericAliases: generic},
					State:     checkpoint.Task, Checkpoint: strings.TrimSpace(checkpoint.CompatibilityRevision), Complete: record.MaterializerCompleteness == indexstore.CompletenessComplete,
				})
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		workflows, err := tx.ListWorkflowConfigurations(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: s.config.ManifestRepository})
		if err != nil {
			return err
		}
		for _, record := range workflows {
			result.Workflows = append(result.Workflows, developmentautomation.WorkflowPlanningRecord{Scope: record.Key.Scope, Coordinate: record.Coordinate, EventID: record.EventID, Configuration: record.Configuration, Completeness: record.Completeness})
		}
		coverage, err := tx.Coverage(ctx, s.config.ManifestRepository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, s.config.ManifestRepository)
		if err != nil {
			return err
		}
		completeness, _ := indexstore.AggregateCoverage(coverage, gaps)
		if completeness != indexstore.CompletenessComplete {
			result.Complete = false
		}
		for i := range result.Tasks {
			task := &result.Tasks[i]
			project := strings.TrimSpace(task.State.Project)
			if project == "" && len(task.State.ProjectIDs) != 0 {
				project = strings.TrimSpace(task.State.ProjectIDs[0])
			}
			policySnapshot, err := tx.TeamPolicySnapshot(ctx, s.config.ManifestRepository, generation, indexstore.PermissionEvidenceQuery{Team: task.State.TeamID, Signer: s.config.AutomationPrincipal})
			if err != nil {
				return err
			}
			var exactGrant *indexstore.RoleGrantRecord
			for j := range policySnapshot.RoleGrants {
				if policySnapshot.RoleGrants[j].GrantID == s.config.GrantReference {
					if exactGrant != nil {
						return errors.New("configured automation grant is ambiguous")
					}
					exactGrant = &policySnapshot.RoleGrants[j]
				}
			}
			resolveEvidence := func(method string) (developmentautomation.RepositoryEvidence, error) {
				evidence := developmentautomation.RepositoryEvidence{Repository: s.config.ManifestRepository, GrantReference: s.config.GrantReference, Generation: generation}
				decision := resolver.ResolveSnapshot(policySnapshot, teampolicy.PermissionRequest{Repository: s.config.ManifestRepository, Signer: s.config.AutomationPrincipal, CommandAt: now.Unix(), Team: task.State.TeamID, Project: project, Method: method, GrantReference: s.config.GrantReference})
				if decision.Resolution != indexstore.AuthorizationAllowed || decision.GrantID != s.config.GrantReference || decision.RootPrincipal != s.config.AutomationPrincipal || exactGrant == nil || exactGrant.Completeness != indexstore.CompletenessComplete || !strings.EqualFold(string(exactGrant.State), "ACTIVE") || exactGrant.Key.Principal != s.config.AutomationPrincipal {
					return evidence, nil
				}
				roles := taskfabric.ServiceRolesForGrantRoles(decision.EffectiveRoles)
				for _, role := range roles {
					evidence.GrantRoles = append(evidence.GrantRoles, string(role))
				}
				evidence.Complete = result.Complete && decision.Completeness == indexstore.CompletenessComplete
				evidence.PolicyEventID, evidence.GrantState, evidence.GrantPrincipal = decision.PolicyRevision, "ACTIVE", decision.RootPrincipal
				evidence.GrantMethods, evidence.GrantRepositories = append([]string(nil), decision.MethodScopes...), append([]string(nil), decision.RepositoryScopes...)
				evidence.WorkerIdentity, evidence.ReviewerIdentity = decision.WorkerIdentity, decision.ReviewerIdentity
				policyEvent, found, err := tx.ValidEvent(ctx, decision.PolicyRevision)
				if err != nil {
					return evidence, err
				}
				if !found {
					evidence.Complete = false
					return evidence, nil
				}
				var event gonostr.Event
				if err := json.Unmarshal(policyEvent.Raw, &event); err != nil {
					return evidence, fmt.Errorf("decode repository policy event: %w", err)
				}
				entity, err := protocol.ValidateCollaborationEntityEvent(&event)
				if err != nil {
					return evidence, fmt.Errorf("validate repository policy event: %w", err)
				}
				policy, err := protocol.DecodeRepositoryPolicy(*entity)
				if err != nil {
					return evidence, err
				}
				evidence.Coordinator, err = policy.Coordination.EpochAuthority()
				if err != nil {
					return evidence, err
				}
				evidence.WorkflowRequired = policy.ResolvedWorkflowMode() == protocol.WorkflowModeRequired
				return evidence, nil
			}
			task.EvidenceByMethod = map[string]developmentautomation.RepositoryEvidence{}
			for _, method := range []string{"task/close", "task/update"} {
				evidence, err := resolveEvidence(method)
				if err != nil {
					return err
				}
				task.EvidenceByMethod[method] = evidence
			}
			task.Evidence = task.EvidenceByMethod["task/close"]
		}
		return nil
	})
	return result, err
}

func (s manifestAutomationSnapshot) Evidence(ctx context.Context, action developmentautomation.PlannedAction) (developmentautomation.RepositoryEvidence, error) {
	snapshot, err := s.load(ctx)
	if err != nil {
		return developmentautomation.RepositoryEvidence{}, err
	}
	evidence := snapshot.Evidence
	for _, task := range snapshot.Tasks {
		if task.State.ID == strings.TrimSpace(fmt.Sprint(action.Params["task_id"])) {
			evidence = task.Evidence
			if methodEvidence, ok := task.EvidenceByMethod[action.Method]; ok {
				evidence = methodEvidence
			}
			evidence.TaskCheckpoint = task.Checkpoint
			break
		}
	}
	for _, workflow := range snapshot.Workflows {
		if workflow.Coordinate == action.Workflow {
			evidence.Workflow, evidence.WorkflowEventID = workflow.Coordinate, workflow.EventID
			break
		}
	}
	return evidence, nil
}

func (s manifestAutomationSnapshot) OperationObserved(ctx context.Context, repository, eventID string) (bool, error) {
	return automationOperationMaterialized(ctx, s.config.LocalIndexPath, repository, eventID)
}

func (s manifestAutomationSnapshot) OperationMatches(ctx context.Context, action developmentautomation.PlannedAction, eventID string) (bool, error) {
	if eventID == "" {
		return false, nil
	}
	store, err := indexsqlite.OpenReadOnly(ctx, s.config.LocalIndexPath, indexsqlite.Options{})
	if err != nil {
		return false, err
	}
	defer store.Close()
	matched := false
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		record, found, err := tx.ValidEvent(ctx, eventID)
		if err != nil || !found {
			return err
		}
		if record.InputSequence == 0 {
			return nil
		}
		inputs, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: action.Repository, AfterInputSequence: record.InputSequence - 1, ThroughInputSequence: record.InputSequence})
		if err != nil {
			return err
		}
		applied := false
		for _, input := range inputs {
			if input.Event.EventID == eventID && input.Disposition != nil && input.Disposition.Disposition == indexstore.DispositionApplied {
				applied = true
			}
		}
		if !applied {
			return nil
		}
		var event gonostr.Event
		if err := json.Unmarshal(record.Raw, &event); err != nil {
			return err
		}
		operation, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			return err
		}
		taskID := strings.TrimSpace(fmt.Sprint(action.Params["task_id"]))
		if operation.Domain != protocol.DomainTask || operation.Op != protocol.OpLifecycleTransition || operation.Repository != action.Repository || operation.TaskID != taskID || operation.BaseCheckpoint != action.TaskCheckpoint ||
			operation.Workflow != action.Workflow || operation.WorkflowEventID != action.WorkflowEventID || operation.PolicyEventID != action.PolicyEventID || operation.Grant != action.GrantReference {
			return nil
		}
		var lifecycle struct {
			Status          string                  `json:"status"`
			StatusCategory  protocol.StatusCategory `json:"status_category"`
			WorkflowStateID string                  `json:"workflow_state_id"`
			Reason          string                  `json:"reason"`
			CloseReason     string                  `json:"close_reason"`
		}
		if err := json.Unmarshal(operation.Value, &lifecycle); err != nil {
			return err
		}
		target := strings.TrimSpace(fmt.Sprint(action.Params["workflow_state_id"]))
		reason := strings.TrimSpace(fmt.Sprint(action.Params["close_reason"]))
		if action.ExpectedLifecycle != nil {
			expected := action.ExpectedLifecycle
			reasonValue := lifecycle.Reason
			if lifecycle.CloseReason != "" {
				if reasonValue != "" && reasonValue != lifecycle.CloseReason {
					return nil
				}
				reasonValue = lifecycle.CloseReason
			}
			matched = lifecycle.WorkflowStateID == expected.WorkflowStateID && lifecycle.Status == expected.Status && string(lifecycle.StatusCategory) == expected.StatusCategory && reasonValue == expected.Reason
		} else {
			matched = lifecycle.StatusCategory == protocol.StatusCompleted && lifecycle.WorkflowStateID == target && (lifecycle.Reason == reason || lifecycle.CloseReason == reason)
		}
		return nil
	})
	return matched, err
}
