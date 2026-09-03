package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// CycleListSchema is the stable cycle read schema.
const CycleListSchema = "manifest.cycle-list.v1"

// CycleView is the projected cycle a reader needs, with the evidence that
// projection rests on. Completeness travels with the view rather than beside it
// so a caller cannot render the cycle and forget the qualification.
type CycleView struct {
	Coordinate      string `json:"coordinate"`
	ID              string `json:"id"`
	Repository      string `json:"repository"`
	Team            string `json:"team,omitempty"`
	Scope           string `json:"scope"`
	EventID         string `json:"event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`
	Author          string `json:"author"`
	CreatedAt       int64  `json:"created_at"`

	Name        string                       `json:"name"`
	Action      protocol.CycleRevisionAction `json:"action"`
	Sequence    uint32                       `json:"sequence"`
	Creator     string                       `json:"creator"`
	TimeZone    string                       `json:"time_zone"`
	StartDate   string                       `json:"start_date"`
	EndDate     string                       `json:"end_date"`
	Cooldown    uint8                        `json:"cooldown_days"`
	DurationDay int                          `json:"duration_days"`
	// Phase is derived from the signed dates and the evaluation instant, so it
	// is reported rather than stored.
	Phase          protocol.CyclePhase              `json:"phase"`
	RolloverPolicy protocol.CycleRolloverPolicy     `json:"rollover_policy"`
	AutoAssignment protocol.CycleAutoAssignmentRule `json:"auto_assignment"`
	Closed         bool                             `json:"closed"`

	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	Cycle        protocol.CycleV1        `json:"definition"`
}

// NewCycleView renders one projected revision at an evaluation instant.
func NewCycleView(revision cycle.Revision, at time.Time) CycleView {
	payload := revision.Cycle
	scope, _ := payload.Scope()
	duration, _ := protocol.CycleDurationDays(payload)
	return CycleView{
		Coordinate: revision.Key.Coordinate, ID: payload.ID,
		Repository: payload.Repository, Team: payload.Team, Scope: scope,
		EventID: revision.EventID, PreviousEventID: revision.PreviousEventID,
		Author: revision.Author, CreatedAt: revision.CreatedAt,
		Name: payload.Name, Action: payload.Action, Sequence: payload.Sequence,
		Creator: payload.Creator, TimeZone: payload.TimeZone,
		StartDate: payload.StartDate, EndDate: payload.EndDate,
		Cooldown: payload.CooldownDays, DurationDay: duration,
		Phase: protocol.CyclePhaseAt(payload, at), RolloverPolicy: payload.RolloverPolicy,
		AutoAssignment: payload.AutoAssignment, Closed: payload.Closed(),
		Completeness: revision.Completeness, Reason: revision.Reason, Cycle: payload,
	}
}

// CycleListResult is the stable result of one cycle listing.
type CycleListResult struct {
	Schema     string      `json:"schema"`
	Repository string      `json:"repository"`
	Scope      string      `json:"scope,omitempty"`
	Cycles     []CycleView `json:"cycles"`
}

// dispatchCycleQuery answers the read half of the cycle surface from the local
// projection. Reads never publish and never sign, so they are routed directly
// rather than through durable execution.
//
// An incomplete projection is refused unless the caller explicitly accepted
// qualified evidence: a scope whose sequence chain has a gap would otherwise
// read as a settled schedule with a cycle silently missing from the middle of
// it.
func (h *Handler) dispatchCycleQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, now time.Time) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	switch descriptor.Name {
	case "cycle/list":
		if h == nil || h.Cycles == nil {
			// A nil reader refuses rather than reporting an empty schedule: "this
			// repository plans no cycles" and "this deployment does not index
			// cycles" are different answers.
			return nil, fmt.Errorf("cycle projection is unavailable")
		}
		query, err := cycleListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		revisions, err := h.Cycles.ListCycles(ctx, query)
		if err != nil {
			return nil, err
		}
		result := CycleListResult{
			Schema: CycleListSchema, Repository: repository, Scope: query.Scope,
			Cycles: make([]CycleView, 0, len(revisions)),
		}
		allowIncomplete := boolParam(params, "allow_incomplete")
		for _, revision := range revisions {
			view := NewCycleView(revision, now)
			result.Cycles = append(result.Cycles, view)
			if err := requireCompleteCycleEvidence(view, allowIncomplete); err != nil {
				return result, err
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported cycle query %q", descriptor.Name)
	}
}

func cycleListQuery(params map[string]any, repository string) (cycle.ListQuery, error) {
	query := cycle.ListQuery{Repository: repository, IncludeClosed: boolParam(params, "include_closed")}
	if team := strings.TrimSpace(stringParam(params, "team")); team != "" {
		// A listing names a scope, not a filter: the scope is the entity's own
		// address, so a team coordinate anchored elsewhere is refused rather than
		// silently returning that repository's cycles.
		scope, err := protocol.CycleScope(repository, team)
		if err != nil {
			return cycle.ListQuery{}, err
		}
		query.Scope = scope
	}
	if raw := strings.TrimSpace(stringParam(params, "phase")); raw != "" {
		phase := protocol.CyclePhase(raw)
		if !phase.Valid() {
			return cycle.ListQuery{}, fmt.Errorf("phase must be one of upcoming, current, past, or closed")
		}
		query.Phase = phase
	}
	if raw := stringParam(params, "limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			return cycle.ListQuery{}, fmt.Errorf("limit must be a positive integer")
		}
		query.Limit = limit
	}
	return query, nil
}

func requireCompleteCycleEvidence(view CycleView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("cycle %s evidence is %s: %s", view.Coordinate, view.Completeness, view.Reason)
}
