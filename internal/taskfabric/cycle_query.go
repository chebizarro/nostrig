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

// Stable cycle read schemas.
const (
	CycleListSchema = "manifest.cycle-list.v1"
	CycleReadSchema = "manifest.cycle-get.v1"
)

// CycleReadService is the projection a cycle read answers from. It is an
// interface rather than the concrete resolver so a deployment that does not
// index cycles has nothing to attach, and a nil service refuses instead of
// reporting an empty schedule.
type CycleReadService interface {
	List(ctx context.Context, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error)
	ResolveCurrent(ctx context.Context, request cycle.ResolutionRequest) (cycle.ResolutionDecision, error)
	ResolveRevision(ctx context.Context, request cycle.ResolutionRequest) (cycle.ResolutionDecision, error)
}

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

	Name               string                       `json:"name"`
	Action             protocol.CycleRevisionAction `json:"action"`
	Sequence           uint32                       `json:"sequence"`
	Creator            string                       `json:"creator"`
	PredecessorCycle   string                       `json:"predecessor_cycle,omitempty"`
	PredecessorEventID string                       `json:"predecessor_event_id,omitempty"`
	TimeZone           string                       `json:"time_zone"`
	StartDate          string                       `json:"start_date"`
	EndDate            string                       `json:"end_date"`
	Cooldown           uint8                        `json:"cooldown_days"`
	DurationDays       int                          `json:"duration_days"`
	// Phase is derived from the signed dates and the evaluation instant, so it is
	// reported rather than stored.
	Phase          protocol.CyclePhase              `json:"phase"`
	RolloverPolicy protocol.CycleRolloverPolicy     `json:"rollover_policy"`
	AutoAssignment protocol.CycleAutoAssignmentRule `json:"auto_assignment"`
	// CapacityPoints and the scope targets are the cycle's own signed planning
	// thresholds. They are reported as written; a live measurement against them
	// is the velocity service, not a projection field.
	CapacityPoints    *int32 `json:"capacity_points,omitempty"`
	ScopeTargetTasks  *int32 `json:"scope_target_tasks,omitempty"`
	ScopeTargetPoints *int32 `json:"scope_target_points,omitempty"`
	Closed            bool   `json:"closed"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// ChainReason names a scope-chain problem separately from Reason, because a
	// cycle can be a well-formed successor of its own previous revision and still
	// sit behind a gap in its scope's numbering.
	ChainReason indexstore.ReasonCode `json:"chain_reason,omitempty"`
	Cycle       protocol.CycleV1      `json:"definition"`
}

// NewCycleView renders one projected record at an evaluation instant.
func NewCycleView(record indexstore.CycleRecord, at time.Time) CycleView {
	payload := record.Clone().Cycle
	scope, _ := payload.Scope()
	duration, _ := protocol.CycleDurationDays(payload)
	return CycleView{
		Coordinate: record.Coordinate, ID: payload.ID,
		Repository: payload.Repository, Team: payload.Team, Scope: scope,
		EventID: record.EventID, PreviousEventID: record.PreviousEventID,
		Author: record.Author, CreatedAt: record.CreatedAt,
		Name: payload.Name, Action: payload.Action, Sequence: payload.Sequence,
		Creator: payload.Creator, PredecessorCycle: payload.PredecessorCycle,
		PredecessorEventID: payload.PredecessorEventID, TimeZone: payload.TimeZone,
		StartDate: payload.StartDate, EndDate: payload.EndDate,
		Cooldown: payload.CooldownDays, DurationDays: duration,
		Phase: cycle.PhaseAt(payload, at), RolloverPolicy: payload.RolloverPolicy,
		AutoAssignment: payload.AutoAssignment, CapacityPoints: payload.CapacityPoints,
		ScopeTargetTasks: payload.ScopeTargetTasks, ScopeTargetPoints: payload.ScopeTargetPoints,
		Closed: payload.Closed(), Generation: record.ProjectionGeneration,
		Completeness: record.Completeness, Reason: record.Reason, ChainReason: record.ChainReason,
		Cycle: payload,
	}
}

// CycleListResult is the stable result of one cycle listing.
type CycleListResult struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Scope      string `json:"scope,omitempty"`
	// EvaluatedAt is the instant every phase in this listing was derived at. It
	// is reported because a phase is a function of the clock, and a reader
	// comparing two listings has to know which clock each used.
	EvaluatedAt int64       `json:"evaluated_at"`
	Cycles      []CycleView `json:"cycles"`
}

// CycleReadResult is the stable result of one cycle read.
type CycleReadResult struct {
	Schema      string     `json:"schema"`
	Repository  string     `json:"repository"`
	Coordinate  string     `json:"coordinate"`
	Found       bool       `json:"found"`
	EvaluatedAt int64      `json:"evaluated_at"`
	Cycle       *CycleView `json:"cycle,omitempty"`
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
	if h == nil || h.CycleResolver == nil {
		// A nil reader refuses rather than reporting an empty schedule: "this
		// repository plans no cycles" and "this deployment does not index cycles"
		// are different answers.
		return nil, fmt.Errorf("cycle projection is unavailable")
	}
	at, err := cycleEvaluationInstant(params, now)
	if err != nil {
		return nil, err
	}
	allowIncomplete := boolParam(params, "allow_incomplete")

	switch descriptor.Name {
	case "cycle/list":
		query, phase, limit, err := cycleListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		records, err := h.CycleResolver.List(ctx, query)
		if err != nil {
			return nil, err
		}
		result := CycleListResult{
			Schema: CycleListSchema, Repository: repository, Scope: query.Scope,
			EvaluatedAt: at.Unix(), Cycles: make([]CycleView, 0, len(records)),
		}
		for _, record := range records {
			view := NewCycleView(record, at)
			if phase != "" && view.Phase != phase {
				// The phase filter is applied here rather than in SQL because a
				// phase is derived by converting an instant into the cycle's own
				// signed zone, which the store cannot do.
				continue
			}
			result.Cycles = append(result.Cycles, view)
			if err := requireCompleteCycleEvidence(view, allowIncomplete); err != nil {
				return result, err
			}
			if limit > 0 && len(result.Cycles) == limit {
				break
			}
		}
		return result, nil
	case "cycle/get":
		coordinate := strings.TrimSpace(stringParam(params, "cycle"))
		anchor, err := protocol.CycleCoordinateRepository(coordinate)
		if err != nil {
			return nil, fmt.Errorf("cycle: %w", err)
		}
		if anchor != repository {
			return nil, fmt.Errorf("cycle is not anchored in repository %s", repository)
		}
		request := cycle.ResolutionRequest{
			Repository: repository, Coordinate: coordinate, RequireComplete: !allowIncomplete,
		}
		decision := cycle.ResolutionDecision{}
		if eventID := strings.TrimSpace(stringParam(params, "event_id")); eventID != "" {
			request.EventID = eventID
			decision, err = h.CycleResolver.ResolveRevision(ctx, request)
		} else {
			decision, err = h.CycleResolver.ResolveCurrent(ctx, request)
		}
		if err != nil {
			return nil, err
		}
		result := CycleReadResult{
			Schema: CycleReadSchema, Repository: repository, Coordinate: coordinate,
			Found: decision.Found, EvaluatedAt: at.Unix(),
		}
		if !decision.Found {
			if decision.Resolution == indexstore.AuthorizationUnresolved && !allowIncomplete {
				return result, fmt.Errorf("cycle %s evidence is unresolved: %s", coordinate, decision.Evidence.Detail)
			}
			return result, nil
		}
		view := cycleViewFromDecision(decision, at)
		result.Cycle = &view
		if !allowIncomplete && decision.Resolution != indexstore.AuthorizationAllowed {
			return result, fmt.Errorf("cycle %s evidence is %s: %s", coordinate,
				decision.Evidence.SequenceCompleteness, decision.Evidence.Reason)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported cycle query %q", descriptor.Name)
	}
}

// cycleViewFromDecision renders a resolved cycle. The decision already carries
// the split evidence, so the view reports the weaker of the two halves rather
// than silently choosing one.
func cycleViewFromDecision(decision cycle.ResolutionDecision, at time.Time) CycleView {
	record := indexstore.CycleRecord{
		Key: indexstore.CycleKey{Repository: decision.Repository}, Coordinate: decision.Coordinate,
		ProjectionGeneration: decision.Evidence.Generation, Cycle: decision.Cycle,
		EventID: decision.EventID, PreviousEventID: decision.PreviousEventID,
		Author: decision.Author, CreatedAt: decision.CreatedAt,
		Completeness: decision.Evidence.RecordCompleteness, Reason: decision.Evidence.Reason,
		ChainReason: decision.Evidence.SequenceReason,
	}
	if decision.Evidence.SequenceCompleteness != indexstore.CompletenessComplete {
		record.Completeness = decision.Evidence.SequenceCompleteness
	}
	// The phase is derived at the instant this read reports, not at the one the
	// resolver happened to use. A response whose evaluated_at and phase described
	// two different moments would be unusable for exactly the comparison
	// evaluated_at exists to enable.
	return NewCycleView(record, at)
}

// cycleListQuery returns the store query, the phase filter applied over derived
// phases, and the caller's limit.
//
// The limit is deliberately not pushed into the store when a phase filter is
// present: the store cannot evaluate a phase, so a limited scan could return ten
// upcoming cycles and hide every current one behind them. It is applied after
// filtering instead, which also keeps completeness qualification covering
// exactly the rows the caller is handed.
func cycleListQuery(params map[string]any, repository string) (indexstore.CycleQuery, protocol.CyclePhase, int, error) {
	query := indexstore.CycleQuery{Repository: repository, IncludeClosed: boolParam(params, "include_closed")}
	if team := strings.TrimSpace(stringParam(params, "team")); team != "" {
		// A listing names a scope, not a filter: the scope is the entity's own
		// address, so a team coordinate anchored elsewhere is refused rather than
		// silently returning that repository's cycles.
		scope, err := protocol.CycleScope(repository, team)
		if err != nil {
			return indexstore.CycleQuery{}, "", 0, err
		}
		query.Scope = scope
	}
	phase := protocol.CyclePhase("")
	if raw := strings.TrimSpace(stringParam(params, "phase")); raw != "" {
		phase = protocol.CyclePhase(raw)
		if !phase.Valid() {
			return indexstore.CycleQuery{}, "", 0, fmt.Errorf("phase must be one of upcoming, current, past, or closed")
		}
		if phase == protocol.CyclePhaseClosed {
			// Asking for closed cycles and excluding them would return nothing
			// and look like an empty history.
			query.IncludeClosed = true
		}
	}
	limit := 0
	if raw := stringParam(params, "limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return indexstore.CycleQuery{}, "", 0, fmt.Errorf("limit must be a positive integer")
		}
		limit = parsed
		if phase == "" {
			query.Limit = parsed
		}
	}
	return query, phase, limit, nil
}

// cycleEvaluationInstant reads the optional evaluation time a phase is derived
// at. It changes what a reader is told about today; it never changes canonical
// state, which is why it is a read parameter and not a signed field.
func cycleEvaluationInstant(params map[string]any, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(stringParam(params, "at"))
	if raw == "" {
		return now.UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("at must be an RFC 3339 instant")
	}
	return parsed.UTC(), nil
}

func requireCompleteCycleEvidence(view CycleView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	reason := view.Reason
	if reason == "" {
		reason = view.ChainReason
	}
	return fmt.Errorf("cycle %s evidence is %s: %s", view.Coordinate, view.Completeness, reason)
}
