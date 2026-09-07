package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexer"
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
	return s.loadSnapshot(ctx, false)
}

func (s manifestAutomationSnapshot) loadSnapshot(ctx context.Context, includeParents bool) (developmentautomation.MagicWordSnapshot, error) {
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
	result := developmentautomation.MagicWordSnapshot{Repository: s.config.ManifestRepository, ConfiguredCoordinator: s.config.Coordinator, ConfiguredPrincipal: s.config.AutomationPrincipal, ConfiguredGrantReference: s.config.GrantReference, NotesByTask: map[string][]developmentautomation.MaterializedParentNote{}, HierarchyByParent: map[string]developmentautomation.ParentHierarchyEvidence{}}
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
					State:     checkpoint.Task, Checkpoint: strings.TrimSpace(checkpoint.CompatibilityRevision), Complete: record.MaterializerCompleteness == indexstore.CompletenessComplete && !record.MissingSeedProvenance,
				})
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		if includeParents {
			parentIDs := map[string]bool{}
			for _, task := range result.Tasks {
				parent := strings.TrimSpace(task.State.ParentID)
				if parent == "" {
					parent = strings.TrimSpace(task.State.Epic)
				}
				if parent != "" {
					parentIDs[parent] = true
				}
			}
			for parentID := range parentIDs {
				page, err := tx.Hierarchy(ctx, generation, indexstore.HierarchyQuery{Repository: s.config.ManifestRepository, RootTaskID: parentID, IncludeDeleted: true, Limit: indexstore.MaxHierarchyNodes, AllowIncomplete: true})
				if err != nil {
					return err
				}
				if page.NextCursor != "" {
					return errors.New("automation parent hierarchy exceeds the bounded complete page")
				}
				root, nodes, err := indexer.ValidateHierarchyPage(ctx, tx, generation, page)
				if err != nil {
					return err
				}
				ids := make([]string, 0, len(nodes))
				for _, node := range nodes {
					if node.Depth == 1 {
						ids = append(ids, node.Key.TaskID)
					}
				}
				sort.Strings(ids)
				rootRecord, found, err := tx.Task(ctx, root.Key, generation)
				if err != nil || !found {
					if err == nil {
						err = errors.New("automation parent task projection is unavailable")
					}
					return err
				}
				canonicalParent, comments, err := indexer.ValidateTaskComments(ctx, tx, root.Key, generation, rootRecord)
				if err != nil {
					return err
				}
				complete := page.Proof.Completeness == indexstore.CompletenessComplete && !page.Proof.MissingSeedProvenance && page.Proof.TaskCount == uint64(len(ids)+1) && canonicalParent.MaterializerCompleteness == indexstore.CompletenessComplete && !canonicalParent.MissingSeedProvenance
				result.HierarchyByParent[parentID] = developmentautomation.ParentHierarchyEvidence{Complete: complete, PendingParents: int(page.Proof.PendingCount), ChildIDs: ids}
				for _, note := range comments {
					if note.Current.Mode == protocol.CommentModeNote && !note.Current.Deleted {
						result.NotesByTask[parentID] = append(result.NotesByTask[parentID], developmentautomation.MaterializedParentNote{OperationID: note.Current.CurrentRevisionID, Body: note.Current.Body})
					}
				}
			}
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
				decision := resolver.ResolveSnapshot(policySnapshot, teampolicy.PermissionRequest{Repository: s.config.ManifestRepository, Signer: s.config.AutomationPrincipal, CommandAt: now.Unix(),
					// The planner is deciding what it may publish now, so it asks
					// the live question against its own clock.
					Check: teampolicy.AuthorityCheckDispatchLive,
					Team:  task.State.TeamID, Project: project, Method: method, GrantReference: s.config.GrantReference})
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
			for _, method := range []string{"task/close", "task/update", "task/note-add", "task/get"} {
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

func (s manifestAutomationSnapshot) loadParent(ctx context.Context, trigger developmentautomation.ActionRecord) (developmentautomation.ParentPlanningSnapshot, error) {
	base, err := s.loadSnapshot(ctx, true)
	if err != nil {
		return developmentautomation.ParentPlanningSnapshot{}, err
	}
	out := developmentautomation.ParentPlanningSnapshot{Complete: base.Complete, Generation: base.Generation, Repository: base.Repository, ConfiguredCoordinator: base.ConfiguredCoordinator, ConfiguredPrincipal: base.ConfiguredPrincipal, ConfiguredGrantReference: base.ConfiguredGrantReference}
	childID := strings.TrimSpace(fmt.Sprint(trigger.Action.Params["task_id"]))
	for _, task := range base.Tasks {
		if task.State.ID == childID {
			out.TriggeredChild, out.TriggeredChildFound, out.TriggeredChildReadable = task, true, true
			break
		}
	}
	if !out.TriggeredChildFound {
		return out, nil
	}
	parentID := strings.TrimSpace(out.TriggeredChild.State.ParentID)
	if parentID == "" {
		parentID = strings.TrimSpace(out.TriggeredChild.State.Epic)
	}
	for _, task := range base.Tasks {
		if task.State.ID == parentID {
			out.Parent, out.ParentFound, out.ParentReadable = task, true, true
			break
		}
	}
	hierarchy, ok := base.HierarchyByParent[parentID]
	if !ok {
		return out, nil
	}
	out.ChildrenComplete, out.PendingParents = hierarchy.Complete, hierarchy.PendingParents
	byID := map[string]developmentautomation.TaskPlanningRecord{}
	for _, task := range base.Tasks {
		byID[task.State.ID] = task
	}
	out.ChildrenReadable = true
	for _, id := range hierarchy.ChildIDs {
		task, found := byID[id]
		if !found {
			out.ChildrenReadable = false
			continue
		}
		out.Children = append(out.Children, task)
	}
	out.Notes = append([]developmentautomation.MaterializedParentNote(nil), base.NotesByTask[parentID]...)
	return out, nil
}

// loadRouting reads one complete routing question through the shared
// developmentautomation loader, so the watcher, the CLI dry-run, and the
// acceptance journey can never disagree about what a rule would do.
func (s manifestAutomationSnapshot) loadRouting(ctx context.Context, observation developmentautomation.Observation) (developmentautomation.RoutingPlanningSnapshot, error) {
	var payload developmentautomation.RoutingObservationPayload
	if err := json.Unmarshal(observation.Payload, &payload); err != nil {
		return developmentautomation.RoutingPlanningSnapshot{}, err
	}
	base, err := s.load(ctx)
	if err != nil {
		return developmentautomation.RoutingPlanningSnapshot{}, err
	}
	store, err := indexsqlite.OpenReadOnly(ctx, s.config.LocalIndexPath, indexsqlite.Options{})
	if err != nil {
		return developmentautomation.RoutingPlanningSnapshot{}, err
	}
	defer store.Close()
	snapshot, err := developmentautomation.LoadRoutingSnapshot(ctx, store, s.config.ManifestRepository, payload.Intake, base.Evidence)
	if err != nil {
		return snapshot, err
	}
	snapshot.ConfiguredCoordinator = s.config.Coordinator
	snapshot.ConfiguredPrincipal = s.config.AutomationPrincipal
	snapshot.ConfiguredGrantReference = s.config.GrantReference
	return snapshot, nil
}

// routingIntakeSource observes routing-eligible admitted requests from the
// local projection index.
func routingIntakeSource(config developmentautomation.AutomationConfig) developmentautomation.BoundObservationSource {
	return developmentautomation.BoundObservationSource{Name: "routing-intake", Source: &developmentautomation.RoutingIntakeSource{
		Repository: config.ManifestRepository,
		Open: func(ctx context.Context) (indexstore.Store, error) {
			return indexsqlite.OpenReadOnly(ctx, config.LocalIndexPath, indexsqlite.Options{})
		},
	}}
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
		if action.Method == "triage/route" && action.Routing != nil {
			if operation.Domain != protocol.DomainTriage || operation.Op != protocol.OpTriageRoute ||
				operation.Repository != action.Repository || operation.PolicyEventID != action.PolicyEventID ||
				operation.Grant != action.GrantReference {
				return nil
			}
			decision, err := protocol.DecodeIntakeDecision(*operation, int64(event.CreatedAt))
			if err != nil {
				return err
			}
			routing := action.Routing
			matched = decision.Intake == routing.Intake && decision.IntakeEventID == routing.IntakeEventID &&
				decision.RouteTarget != nil && decision.RouteTarget.Type == protocol.IntakeRouteToQueue &&
				decision.RouteTarget.Queue == routing.Queue && string(decision.Reason) == routing.Reason
			return nil
		}
		taskID := strings.TrimSpace(fmt.Sprint(action.Params["task_id"]))
		if action.Method == "task/note-add" {
			if operation.Domain != protocol.DomainComment || operation.Op != protocol.OpCommentAppend || operation.Repository != action.Repository || operation.TaskID != taskID || operation.BaseCheckpoint != action.TaskCheckpoint || operation.PolicyEventID != action.PolicyEventID || operation.Grant != action.GrantReference || operation.Import != nil {
				return nil
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(operation.Value, &fields); err != nil {
				return err
			}
			if len(fields) != 4 || fields["action"] == nil || fields["mode"] == nil || fields["body"] == nil || fields["format"] == nil {
				return nil
			}
			payload, canonical, err := protocol.CanonicalCommentAppendPayload(operation)
			if err != nil {
				return err
			}
			expected, err := json.Marshal(protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeNote, Body: fmt.Sprint(action.Params["body"]), Format: protocol.CommentFormatPlain})
			if err != nil {
				return err
			}
			matched = bytes.Equal(canonical, expected) && payload.Action == protocol.CommentActionCreate && payload.Mode == protocol.CommentModeNote && payload.Format == protocol.CommentFormatPlain
			return nil
		}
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
