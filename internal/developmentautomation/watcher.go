package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type BoundObservationSource struct {
	Name   string
	Source ObservationSource
}
type ObservationEvidenceFunc func(context.Context, Observation) (RepositoryEvidence, error)

type DecisionPlanner interface {
	PlanDecisions(context.Context, Observation) ([]ActionDecision, error)
}

type RevisionedDecisionPlanner interface {
	DecisionPlanner
	RuleRevision() string
}

type DigestDecisionPlanner interface {
	RevisionedDecisionPlanner
	PlannerID() string
	ObservationDigest(Observation) (string, bool, error)
}

type MaterializedDecisionPlanner interface {
	PlannerID() string
	RuleRevision() string
	TriggerDigest(ActionRecord) (string, bool, error)
	PlanMaterialized(context.Context, ActionRecord) ([]ActionDecision, error)
}

type Watcher struct {
	Sources              []BoundObservationSource
	Store                *SQLiteStore
	Planner              Planner
	DecisionPlanner      DecisionPlanner
	Planners             []DigestDecisionPlanner
	MaterializedPlanners []MaterializedDecisionPlanner
	ForgeWriters         []BoundForgeWriter
	Evidence             ObservationEvidenceFunc
	Runtime              *Runtime
	Decisions            []ActionDecision
	Now                  func() time.Time
}

func (w *Watcher) RunOnce(ctx context.Context) error {
	return w.run(ctx, "")
}

// RunSource performs the same authenticated Poll/cursor/commit/planner path as
// RunOnce, restricted to one configured source binding.
func (w *Watcher) RunSource(ctx context.Context, sourceName string) error {
	if strings.TrimSpace(sourceName) == "" {
		return errors.New("automation watcher source name is required")
	}
	return w.run(ctx, sourceName)
}

func (w *Watcher) run(ctx context.Context, sourceName string) error {
	if w == nil || w.Store == nil {
		return errors.New("automation watcher store is required")
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	cursors := map[string]string{}
	combined := map[LogicalKey]Observation{}
	matchedSource := false
	for _, bound := range w.Sources {
		if sourceName != "" && bound.Name != sourceName {
			continue
		}
		matchedSource = true
		if bound.Name == "" || bound.Source == nil {
			return errors.New("automation watcher source binding is invalid")
		}
		cursor, err := w.Store.SourceCursor(ctx, bound.Name)
		if err != nil {
			return err
		}
		batch, err := bound.Source.Poll(ctx, ObservationCursor(cursor))
		if err != nil {
			return err
		}
		cursors[bound.Name] = string(batch.Cursor)
		for _, observation := range batch.Observations {
			if current, ok := combined[observation.LogicalKey]; ok {
				observation, err = mergeObservations(current, observation)
				if err != nil {
					return err
				}
			}
			combined[observation.LogicalKey] = observation
		}
	}
	if sourceName != "" && !matchedSource {
		return errors.New("automation watcher source binding is not configured")
	}
	keys := make([]string, 0, len(combined))
	for key := range combined {
		keys = append(keys, string(key))
	}
	sort.Strings(keys)
	observations := make([]Observation, 0, len(keys))
	for _, key := range keys {
		observations = append(observations, combined[LogicalKey(key)])
	}
	if err := w.Store.CommitObservationBatch(ctx, cursors, observations, now()); err != nil {
		return err
	}
	if w.Runtime != nil {
		actions, err := w.Store.ListActions(ctx)
		if err != nil {
			return err
		}
		for _, action := range actions {
			if action.Artifact == nil || action.State == ActionMaterialized || action.State == ActionConflicted || action.State == ActionRejected || action.State == ActionSuppressed {
				continue
			}
			if _, err := w.Runtime.Retry(ctx, action.Action.ActionKey); err != nil {
				return err
			}
		}
	}
	if len(w.Planners) != 0 {
		if err := w.runDigestPlanners(ctx, now()); err != nil {
			return err
		}
	}
	if w.Planner == nil && w.DecisionPlanner == nil {
		return w.runPostMaterialization(ctx, now())
	}
	if w.Planner != nil && w.Evidence == nil {
		return errors.New("automation watcher evidence provider is required")
	}
	ruleRevision := ""
	pending, err := w.Store.PendingObservations(ctx)
	if planner, ok := w.DecisionPlanner.(RevisionedDecisionPlanner); ok {
		ruleRevision = planner.RuleRevision()
		pending, err = w.Store.PendingObservationsForRule(ctx, ruleRevision)
	}
	if err != nil {
		return err
	}
	w.Decisions = nil
	for _, observation := range pending {
		var actions []PlannedAction
		retryIncomplete := false
		if w.DecisionPlanner != nil {
			decisions, err := w.DecisionPlanner.PlanDecisions(ctx, observation)
			if err != nil {
				return err
			}
			w.Decisions = append(w.Decisions, decisions...)
			for _, decision := range decisions {
				if decision.Action != nil {
					actions = append(actions, *decision.Action)
				}
				if decision.Action == nil && retryableSuppression(decision.Suppression) {
					retryIncomplete = true
				}
			}
		} else {
			evidence, err := w.Evidence(ctx, observation)
			if err != nil {
				return err
			}
			actions, err = w.Planner.Plan(ctx, observation, evidence)
			if err != nil {
				return err
			}
		}
		for _, action := range actions {
			if w.Runtime != nil {
				existing, err := w.Store.GetAction(ctx, action.ActionKey)
				if err == nil && existing.Artifact != nil {
					continue
				}
				if err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
				if _, err := w.Runtime.Execute(ctx, action); err != nil {
					return err
				}
			} else if _, _, err := w.Store.PutObserved(ctx, action, now()); err != nil {
				return err
			}
		}
		if retryIncomplete {
			continue
		}
		if ruleRevision != "" {
			err = w.Store.MarkObservationPlannedForRule(ctx, observation.LogicalKey, ruleRevision)
		} else {
			err = w.Store.MarkObservationPlanned(ctx, observation.LogicalKey)
		}
		if err != nil {
			return err
		}
	}
	return w.runPostMaterialization(ctx, now())
}

func (w *Watcher) runPostMaterialization(ctx context.Context, now time.Time) error {
	if err := w.runMaterializedPlanners(ctx, now); err != nil {
		return err
	}
	return w.runForgeWrites(ctx, now)
}

func (w *Watcher) runDigestPlanners(ctx context.Context, now time.Time) error {
	planners := append([]DigestDecisionPlanner(nil), w.Planners...)
	sort.Slice(planners, func(i, j int) bool { return planners[i].PlannerID() < planners[j].PlannerID() })
	for i := 1; i < len(planners); i++ {
		if planners[i-1].PlannerID() == planners[i].PlannerID() {
			return errors.New("duplicate automation planner ID")
		}
	}
	observations, err := w.Store.AllObservations(ctx)
	if err != nil {
		return err
	}
	w.Decisions = nil
	type work struct {
		planner     DigestDecisionPlanner
		observation Observation
		digest      string
		actions     []PlannedAction
		retry       bool
	}
	var pending []work
	claims := map[string]PlannedAction{}
	for _, observation := range observations {
		for _, planner := range planners {
			digest, relevant, err := planner.ObservationDigest(observation)
			if err != nil {
				return err
			}
			if !relevant {
				continue
			}
			matched, err := w.Store.PlannerCheckpointMatches(ctx, observation.LogicalKey, planner.PlannerID(), planner.RuleRevision(), digest)
			if err != nil {
				return err
			}
			if matched {
				continue
			}
			decisions, err := planner.PlanDecisions(ctx, observation)
			if err != nil {
				return err
			}
			item := work{planner: planner, observation: observation, digest: digest}
			w.Decisions = append(w.Decisions, decisions...)
			for _, decision := range decisions {
				if decision.Action == nil {
					if retryableSuppression(decision.Suppression) || decision.Suppression == SuppressionAssociation {
						item.retry = true
					}
					continue
				}
				action := *decision.Action
				claim := action.Repository + "\x00" + fmt.Sprint(action.Params["task_id"]) + "\x00" + action.TaskCheckpoint
				if action.Routing != nil {
					// Routing actions are per-intake, not per-task-checkpoint; two
					// different requests routed in one pass are not a collision.
					claim = action.Repository + "\x00routing\x00" + action.Routing.Intake
				}
				if previous, ok := claims[claim]; ok {
					if transitionSemantics(previous) != transitionSemantics(action) {
						return errors.New("concurrent automation planners proposed different transitions from one task checkpoint")
					}
					continue
				}
				claims[claim] = action
				item.actions = append(item.actions, action)
			}
			pending = append(pending, item)
		}
	}
	for _, item := range pending {
		sort.Slice(item.actions, func(i, j int) bool { return item.actions[i].ActionKey < item.actions[j].ActionKey })
		for _, action := range item.actions {
			existing, err := w.Store.GetAction(ctx, action.ActionKey)
			if err == nil && existing.Artifact != nil {
				continue
			}
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			if w.Runtime != nil {
				if _, err := w.Runtime.Execute(ctx, action); err != nil {
					return err
				}
			} else if _, _, err := w.Store.PutObserved(ctx, action, now); err != nil {
				return err
			}
		}
		if item.retry {
			continue
		}
		if err := w.Store.RecordPlannerCheckpoint(ctx, item.observation.LogicalKey, item.planner.PlannerID(), item.planner.RuleRevision(), item.digest, now); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watcher) runMaterializedPlanners(ctx context.Context, now time.Time) error {
	if len(w.MaterializedPlanners) == 0 {
		return nil
	}
	if w.Runtime == nil {
		return errors.New("materialized automation planners require the runtime")
	}
	planners := append([]MaterializedDecisionPlanner(nil), w.MaterializedPlanners...)
	sort.Slice(planners, func(i, j int) bool { return planners[i].PlannerID() < planners[j].PlannerID() })
	for i := 1; i < len(planners); i++ {
		if planners[i-1].PlannerID() == planners[i].PlannerID() {
			return errors.New("duplicate materialized automation planner ID")
		}
	}
	actions, err := w.Store.ListActions(ctx)
	if err != nil {
		return err
	}
	for _, trigger := range actions {
		if trigger.State != ActionMaterialized {
			continue
		}
		matchedID, exact, err := w.Runtime.matchingResult(ctx, trigger)
		if err != nil {
			return err
		}
		if !exact || matchedID != trigger.MaterializedEventID {
			continue
		}
		for _, planner := range planners {
			digest, relevant, err := planner.TriggerDigest(trigger)
			if err != nil {
				return err
			}
			if !relevant {
				continue
			}
			matched, err := w.Store.MaterializedPlannerCheckpointMatches(ctx, trigger.Action.ActionKey, planner.PlannerID(), planner.RuleRevision(), digest, trigger.MaterializedEventID)
			if err != nil {
				return err
			}
			if matched {
				continue
			}
			decisions, err := planner.PlanMaterialized(ctx, trigger)
			if err != nil {
				return err
			}
			w.Decisions = append(w.Decisions, decisions...)
			retry := false
			for _, decision := range decisions {
				if decision.Action == nil {
					if retryableSuppression(decision.Suppression) || decision.Suppression == SuppressionParentUnresolved || decision.Suppression == SuppressionParentHierarchyIncomplete {
						retry = true
					}
					continue
				}
				existing, err := w.Store.GetAction(ctx, decision.Action.ActionKey)
				if err == nil && existing.Artifact != nil {
					continue
				}
				if err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
				if _, err := w.Runtime.Execute(ctx, *decision.Action); err != nil {
					return err
				}
			}
			if retry {
				continue
			}
			if err := w.Store.RecordMaterializedPlannerCheckpoint(ctx, trigger.Action.ActionKey, planner.PlannerID(), planner.RuleRevision(), digest, trigger.MaterializedEventID, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func transitionSemantics(action PlannedAction) string {
	return framedDigest(action.Repository, fmt.Sprint(action.Params["task_id"]), action.TaskCheckpoint, action.Method, action.Workflow, action.WorkflowEventID, fmt.Sprint(action.Params["workflow_state_id"]), action.GrantReference)
}

func retryableSuppression(code SuppressionCode) bool {
	switch code {
	case SuppressionTaskUnresolved, SuppressionWorkflowIncomplete, SuppressionTransitionForbidden, SuppressionGrantIneligible, SuppressionAssociation, SuppressionAssociationCollision, SuppressionTargetInvalid, SuppressionNoTransition, SuppressionRoutingIncomplete:
		return true
	default:
		return false
	}
}

func (w *Watcher) RunWithWebhookWake(ctx context.Context, interval time.Duration, receiver *WebhookReceiver) error {
	if receiver == nil {
		return w.Run(ctx, interval)
	}
	if interval <= 0 {
		return errors.New("automation polling interval must be positive")
	}
	if err := w.RunOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := w.RunOnce(ctx); err != nil {
				return err
			}
		case trigger := <-receiver.Wake():
			if err := w.RunSource(ctx, trigger.SourceName); err != nil {
				receiver.Complete(trigger)
				return err
			}
			receiver.Complete(trigger)
		}
	}
}

func (w *Watcher) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("automation polling interval must be positive")
	}
	if err := w.RunOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := w.RunOnce(ctx); err != nil {
				return err
			}
		}
	}
}
