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

type Watcher struct {
	Sources  []BoundObservationSource
	Store    *SQLiteStore
	Planner  Planner
	Evidence ObservationEvidenceFunc
	Now      func() time.Time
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
	if w.Planner == nil {
		return nil
	}
	if w.Evidence == nil {
		return errors.New("automation watcher evidence provider is required")
	}
	pending, err := w.Store.PendingObservations(ctx)
	if err != nil {
		return err
	}
	for _, observation := range pending {
		evidence, err := w.Evidence(ctx, observation)
		if err != nil {
			return err
		}
		actions, err := w.Planner.Plan(ctx, observation, evidence)
		if err != nil {
			return err
		}
		for _, action := range actions {
			if _, _, err := w.Store.PutObserved(ctx, action, now()); err != nil {
				return err
			}
		}
		if err := w.Store.MarkObservationPlanned(ctx, observation.LogicalKey); err != nil {
			return err
		}
	}
	return nil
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
