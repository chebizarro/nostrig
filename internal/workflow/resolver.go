// Package workflow resolves the single workflow configuration that governs a
// task, together with the evidence that resolution rests on.
//
// Resolution is deliberately not a merge. A task naming a team is governed by
// that team's configuration and nothing else; a task naming no team is governed
// by its repository's. There is no fallback from a team to its repository,
// because a team that has not published a configuration has not adopted the
// repository's -- and quietly substituting one would let a task be validated
// against rules nobody chose for it.
package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ResolutionRequest selects one effective configuration.
type ResolutionRequest struct {
	Repository string `json:"repository"`
	// Team is the exact team coordinate a task names, or empty for the
	// repository-wide configuration.
	Team string `json:"team,omitempty"`
	// EventID pins an exact retained revision. It is how an already-signed
	// operation is re-checked against the configuration it actually ran under.
	EventID string `json:"event_id,omitempty"`
	// RequireComplete refuses a qualified projection. A caller that is about to
	// authorize a mutation sets it; a caller that is only displaying state
	// need not.
	RequireComplete bool `json:"require_complete"`
}

// ResolutionDecision is the fail-closed outcome of one resolution. Absent,
// incomplete, and denied are three different answers and are never collapsed.
type ResolutionDecision struct {
	Resolution   indexstore.AuthorizationResolution     `json:"resolution"`
	Repository   string                                 `json:"repository"`
	Scope        string                                 `json:"scope"`
	Team         string                                 `json:"team,omitempty"`
	Found        bool                                   `json:"found"`
	Generation   string                                 `json:"generation,omitempty"`
	Record       indexstore.WorkflowConfigurationRecord `json:"record"`
	Completeness indexstore.Completeness                `json:"completeness"`
	Reason       indexstore.ReasonCode                  `json:"reason,omitempty"`
	Detail       string                                 `json:"detail,omitempty"`
}

// Configuration returns the resolved configuration. It is only meaningful when
// the decision allowed.
func (d ResolutionDecision) Configuration() protocol.WorkflowConfigurationV1 {
	return d.Record.Configuration
}

// Resolver answers workflow questions from one index.
type Resolver struct{ store indexstore.Store }

// NewResolver builds a resolver over a store.
func NewResolver(store indexstore.Store) (*Resolver, error) {
	if store == nil {
		return nil, fmt.Errorf("workflow resolver requires an index store")
	}
	return &Resolver{store: store}, nil
}

// ResolveCurrent returns the configuration that governs a repository or team
// now.
func (r *Resolver) ResolveCurrent(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	return r.resolve(ctx, request, false)
}

// ResolveRevision returns one exact retained revision and proves it belongs to
// the requested scope. A revision that resolves but names another scope is an
// integrity failure, not a miss.
func (r *Resolver) ResolveRevision(ctx context.Context, request ResolutionRequest) (ResolutionDecision, error) {
	if strings.TrimSpace(request.EventID) == "" {
		return ResolutionDecision{}, fmt.Errorf("workflow revision lookup requires an event id")
	}
	return r.resolve(ctx, request, true)
}

// List returns projected configurations for one repository.
func (r *Resolver) List(ctx context.Context, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	if r == nil || r.store == nil {
		return nil, fmt.Errorf("workflow resolver is unavailable")
	}
	var records []indexstore.WorkflowConfigurationRecord
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListWorkflowConfigurations(ctx, generation, query)
		return e
	})
	return records, err
}

func (r *Resolver) resolve(ctx context.Context, request ResolutionRequest, exact bool) (ResolutionDecision, error) {
	if r == nil || r.store == nil {
		return ResolutionDecision{}, fmt.Errorf("workflow resolver is unavailable")
	}
	scope, err := protocol.WorkflowConfigurationScope(request.Repository, request.Team)
	if err != nil {
		return unresolved(request, "", indexstore.ReasonCoordinateMismatch, err.Error()), nil
	}
	decision := ResolutionDecision{
		Repository: request.Repository, Scope: scope, Team: request.Team,
		Resolution: indexstore.AuthorizationUnresolved, Completeness: indexstore.CompletenessBoundedIncomplete,
	}
	err = r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, request.Repository)
		if e != nil {
			return e
		}
		if !ok {
			decision.Reason = indexstore.ReasonProjectionUnavailable
			decision.Detail = "repository has no active projection generation"
			return nil
		}
		decision.Generation = generation

		// A team-scoped configuration is only as trustworthy as the team it
		// names: an unprojected or still-incomplete team means the scope itself
		// is unproven, so the answer is unresolved rather than "no rules".
		if request.Team != "" {
			team, found, e := tx.Team(ctx, indexstore.TeamKey{Repository: request.Repository, Coordinate: request.Team}, generation)
			if e != nil {
				return e
			}
			if !found {
				decision.Reason = indexstore.ReasonTeamPolicyAbsent
				decision.Detail = "team is not projected in this generation"
				return nil
			}
			if team.Completeness != indexstore.CompletenessComplete {
				decision.Reason = indexstore.ReasonIncompleteTeamEvidence
				decision.Detail = string(team.Reason)
				return nil
			}
		}

		var record indexstore.WorkflowConfigurationRecord
		var found bool
		if exact {
			record, found, e = tx.WorkflowConfigurationRevision(ctx, request.Repository, generation, request.EventID)
		} else {
			record, found, e = tx.WorkflowConfiguration(ctx, indexstore.WorkflowConfigurationKey{Repository: request.Repository, Scope: scope}, generation)
		}
		if e != nil {
			return e
		}
		if !found {
			decision.Found = false
			decision.Reason = indexstore.ReasonProjectionUnavailable
			if exact {
				// A revision this index has not observed may still arrive, so
				// the answer is unresolved rather than a verdict.
				decision.Resolution = indexstore.AuthorizationUnresolved
				decision.Detail = "workflow revision is not retained in this generation"
				return nil
			}
			// A scope with no current configuration is a settled answer: it has
			// published none. Callers distinguish that from missing evidence.
			decision.Resolution = indexstore.AuthorizationDenied
			decision.Completeness = indexstore.CompletenessComplete
			decision.Detail = "no workflow configuration is projected for this scope"
			return nil
		}
		if record.Key.Scope != scope || record.Key.Repository != request.Repository {
			return fmt.Errorf("%w: workflow revision %s belongs to scope %s, not %s",
				indexstore.ErrIntegrityViolation, record.EventID, record.Key.Scope, scope)
		}
		decision.Record, decision.Found = record, true
		decision.Completeness, decision.Reason = record.Completeness, record.Reason
		if record.Completeness != indexstore.CompletenessComplete && request.RequireComplete {
			decision.Resolution = indexstore.AuthorizationUnresolved
			decision.Detail = "workflow projection is qualified"
			return nil
		}
		decision.Resolution = indexstore.AuthorizationAllowed
		return nil
	})
	if err != nil {
		return ResolutionDecision{}, err
	}
	return decision, nil
}

func unresolved(request ResolutionRequest, scope string, reason indexstore.ReasonCode, detail string) ResolutionDecision {
	return ResolutionDecision{
		Resolution: indexstore.AuthorizationUnresolved, Repository: request.Repository, Scope: scope,
		Team: request.Team, Completeness: indexstore.CompletenessBoundedIncomplete, Reason: reason, Detail: detail,
	}
}
