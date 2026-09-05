package developmentautomation

import (
	"context"
	"errors"
	"sort"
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

type Watcher struct {
	Sources         []BoundObservationSource
	Store           *SQLiteStore
	Planner         Planner
	DecisionPlanner DecisionPlanner
	Evidence        ObservationEvidenceFunc
	Runtime         *Runtime
	Decisions       []ActionDecision
	Now             func() time.Time
}

func (w *Watcher) RunOnce(ctx context.Context) error {
	if w == nil || w.Store == nil {
		return errors.New("automation watcher store is required")
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	cursors := map[string]string{}
	combined := map[LogicalKey]Observation{}
	for _, bound := range w.Sources {
		if bound.Name == "" || bound.Source == nil {
			return errors.New("automation watcher source binding is invalid")
		}
		cursor, err := w.Store.SourceCursor(ctx, bound.Name)
		if err != nil {
			return err
		}
		observations, next, err := bound.Source.Observe(ctx, cursor)
		if err != nil {
			return err
		}
		cursors[bound.Name] = next
		for _, observation := range observations {
			if current, ok := combined[observation.LogicalKey]; ok {
				observation, err = mergeObservations(current, observation)
				if err != nil {
					return err
				}
			}
			combined[observation.LogicalKey] = observation
		}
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
			if action.Artifact == nil || action.State == ActionMaterialized || action.State == ActionRejected || action.State == ActionSuppressed {
				continue
			}
			if _, err := w.Runtime.Retry(ctx, action.Action.ActionKey); err != nil {
				return err
			}
		}
	}
	if w.Planner == nil && w.DecisionPlanner == nil {
		return nil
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
	return nil
}

func retryableSuppression(code SuppressionCode) bool {
	switch code {
	case SuppressionTaskUnresolved, SuppressionWorkflowIncomplete, SuppressionTransitionForbidden, SuppressionGrantIneligible:
		return true
	default:
		return false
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
