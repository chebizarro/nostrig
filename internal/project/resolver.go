package project

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Resolver answers project questions from one index.
type Resolver struct{ store indexstore.Store }

// NewResolver builds a resolver over a store.
func NewResolver(store indexstore.Store) (*Resolver, error) {
	if store == nil {
		return nil, fmt.Errorf("project resolver requires an index store")
	}
	return &Resolver{store: store}, nil
}

// ResolveCurrent returns the project a stable coordinate names now, together
// with the effective health and the evidence both rest on.
func (r *Resolver) ResolveCurrent(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	return r.resolve(ctx, request, false)
}

// ResolveRevision returns one exact retained revision and proves it belongs to
// the requested project. A revision that resolves but names another project is
// an integrity failure, not a miss.
func (r *Resolver) ResolveRevision(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	if strings.TrimSpace(request.EventID) == "" {
		return ResolutionDecision{}, fmt.Errorf("project revision lookup requires an event id")
	}
	return r.resolve(ctx, request, true)
}

// resolve reads one project and its health in a single transaction snapshot, so
// a decision can never combine a new revision with a stale health fold.
func (r *Resolver) resolve(ctx context.Context, request ResolutionRequest, exact bool) (ResolutionDecision, error) {
	if r == nil || r.store == nil {
		return ResolutionDecision{}, fmt.Errorf("project resolver is unavailable")
	}
	repository := strings.TrimSpace(request.Repository)
	coordinate := strings.TrimSpace(request.Coordinate)
	if repository == "" || coordinate == "" {
		return ResolutionDecision{}, fmt.Errorf("project resolution requires a repository and a project coordinate")
	}
	key, err := indexstore.ProjectKeyForCoordinate(coordinate)
	if err != nil {
		return ResolutionDecision{}, err
	}
	if key.Repository != repository {
		return ResolutionDecision{}, fmt.Errorf("project %s is not anchored in repository %s", coordinate, repository)
	}

	decision := ResolutionDecision{Repository: repository, Coordinate: coordinate}
	var record indexstore.ProjectRecord
	var health indexstore.ProjectHealthProjectionRecord
	var found, healthFound bool
	var generation string
	var active bool
	err = r.store.View(ctx, func(tx indexstore.ReadTx) error {
		var viewErr error
		generation, active, viewErr = tx.ActiveGeneration(ctx, repository)
		if viewErr != nil || !active {
			return viewErr
		}
		if exact {
			record, found, viewErr = tx.ProjectRevision(ctx, repository, generation, strings.TrimSpace(request.EventID))
		} else {
			record, found, viewErr = tx.Project(ctx, key, generation)
		}
		if viewErr != nil {
			return viewErr
		}
		health, healthFound, viewErr = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		return viewErr
	})
	if err != nil {
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence = Evidence{
			RecordCompleteness: indexstore.CompletenessStale, HealthCompleteness: indexstore.CompletenessStale,
			Reason: indexstore.ReasonProjectionUnavailable, Detail: err.Error(),
		}
		return decision, err
	}
	if !active {
		// A repository with no projection generation has answered nothing yet.
		// Saying so keeps it distinguishable from one that has been indexed and
		// holds no such project.
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence = Evidence{
			RecordCompleteness: indexstore.CompletenessStale, HealthCompleteness: indexstore.CompletenessStale,
			Reason: indexstore.ReasonProjectionUnavailable, Detail: "repository has no active projection generation",
		}
		return decision, nil
	}
	decision.Evidence.Generation = generation
	if !found {
		decision.Resolution = indexstore.AuthorizationDenied
		decision.Evidence.RecordCompleteness = indexstore.CompletenessComplete
		decision.Evidence.HealthCompleteness = indexstore.CompletenessComplete
		decision.Evidence.Reason = ReasonProjectAbsent
		if exact {
			decision.Evidence.Reason = ReasonProjectRevisionUnknown
			decision.Evidence.Detail = "this workspace has not retained that project revision"
		} else {
			decision.Evidence.Detail = "no project is projected for that coordinate"
		}
		return decision, nil
	}
	if record.Coordinate != coordinate {
		// The row exists but belongs to a different root. A caller holding the
		// losing coordinate must be told its project is not canonical, not that
		// it does not exist.
		decision.Resolution = indexstore.AuthorizationUnresolved
		decision.Evidence.RecordCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.HealthCompleteness = indexstore.CompletenessBoundedIncomplete
		decision.Evidence.Reason = ReasonProjectIdentityConflict
		decision.Evidence.Detail = fmt.Sprintf("the canonical project for this identity is %s", record.Coordinate)
		return decision, nil
	}

	decision.Found = true
	decision.Project = record.Project
	decision.EventID = record.EventID
	decision.Evidence.RecordCompleteness = record.Completeness
	decision.Evidence.Reason = record.Reason
	decision.Health = record.Project.Health
	decision.Evidence.HealthCompleteness = indexstore.CompletenessComplete
	if healthFound {
		decision.Health = health.Health
		decision.Evidence.HealthCompleteness = health.Completeness
		decision.Evidence.HealthFrontier = append([]string(nil), health.Frontier...)
		if health.Reason != "" && decision.Evidence.Reason == "" {
			decision.Evidence.Reason = health.Reason
		}
	}
	if request.RequireComplete && !decision.Complete() {
		// A caller that is about to authorize something asked for settled
		// evidence, so partially authoritative data is unresolved rather than
		// returned with a qualification it might not read.
		decision.Resolution = indexstore.AuthorizationUnresolved
		if decision.Evidence.Reason == "" {
			decision.Evidence.Reason = indexstore.ReasonIncompleteProjectEvidence
		}
		if decision.Evidence.Detail == "" {
			decision.Evidence.Detail = "project evidence has not settled"
		}
		return decision, nil
	}
	decision.Resolution = indexstore.AuthorizationAllowed
	return decision, nil
}

// List returns projected projects for one repository in roadmap order.
func (r *Resolver) List(ctx context.Context, query indexstore.ProjectQuery) ([]indexstore.ProjectRecord, error) {
	if r == nil || r.store == nil {
		return nil, fmt.Errorf("project resolver is unavailable")
	}
	var records []indexstore.ProjectRecord
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListProjects(ctx, generation, query)
		return e
	})
	if err != nil {
		return nil, err
	}
	if records == nil {
		records = []indexstore.ProjectRecord{}
	}
	return records, nil
}

// ListHealth returns one project's retained health updates in the fold's
// deterministic causal order, together with the fold itself.
//
// The stored history is the ordering, not the caller's: two readers asking the
// same question of the same generation must see the same sequence, and
// (created_at, event_id) alone would reorder an update that causally follows a
// later-stamped one.
func (r *Resolver) ListHealth(ctx context.Context, request ResolutionRequest) ([]indexstore.ProjectHealthRecord, indexstore.ProjectHealthProjectionRecord, error) {
	if r == nil || r.store == nil {
		return nil, indexstore.ProjectHealthProjectionRecord{}, fmt.Errorf("project resolver is unavailable")
	}
	repository := strings.TrimSpace(request.Repository)
	coordinate := strings.TrimSpace(request.Coordinate)
	if repository == "" || coordinate == "" {
		return nil, indexstore.ProjectHealthProjectionRecord{}, fmt.Errorf("project health listing requires a repository and a project coordinate")
	}
	var updates []indexstore.ProjectHealthRecord
	var projection indexstore.ProjectHealthProjectionRecord
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		updates, e = tx.ListProjectHealthUpdates(ctx, generation, indexstore.ProjectHealthQuery{
			Repository: repository, Project: coordinate, Limit: request.Limit,
		})
		if e != nil {
			return e
		}
		projection, _, e = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		return e
	})
	if err != nil {
		return nil, indexstore.ProjectHealthProjectionRecord{}, err
	}
	return orderHealthByHistory(updates, projection.History), projection, nil
}

// orderHealthByHistory places applied updates in the fold's causal order and
// appends everything else -- pending and rejected updates -- afterwards in
// (created_at, event_id) order, which is the order the store returned them in.
func orderHealthByHistory(updates []indexstore.ProjectHealthRecord, history []string) []indexstore.ProjectHealthRecord {
	byID := make(map[string]indexstore.ProjectHealthRecord, len(updates))
	for _, update := range updates {
		byID[update.EventID] = update
	}
	out := make([]indexstore.ProjectHealthRecord, 0, len(updates))
	placed := make(map[string]struct{}, len(history))
	for _, eventID := range history {
		if update, ok := byID[eventID]; ok {
			out = append(out, update)
			placed[eventID] = struct{}{}
		}
	}
	for _, update := range updates {
		if _, done := placed[update.EventID]; done {
			continue
		}
		out = append(out, update)
	}
	return out
}

// EffectiveHealth reports a project's health from its record and fold. It is
// the one place the fallback rule lives, so a reader cannot forget that an
// unreported project's health is its signed seed rather than nothing.
func EffectiveHealth(record indexstore.ProjectRecord, health indexstore.ProjectHealthProjectionRecord, healthFound bool) protocol.ProjectHealth {
	if healthFound && health.Health.Valid() {
		return health.Health
	}
	return record.Project.Health
}
