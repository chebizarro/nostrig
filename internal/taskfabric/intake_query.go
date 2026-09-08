package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// IntakeView is one projected intake as a read command returns it.
//
// Evidence travels on every row rather than as a top-level warning, exactly as
// it does for a saved view: a caller acting on one intake needs to know whether
// that intake's answer is settled, not whether some other one was.
type IntakeView struct {
	Coordinate string `json:"coordinate"`
	Repository string `json:"repository"`
	Submitter  string `json:"submitter"`
	IntakeID   string `json:"intake_id"`

	HasRequest     bool   `json:"has_request"`
	CurrentEventID string `json:"current_event_id,omitempty"`
	SubmittedAt    int64  `json:"submitted_at,omitempty"`
	Title          string `json:"title,omitempty"`
	Source         string `json:"source,omitempty"`

	State        string `json:"state"`
	StateEventID string `json:"state_event_id,omitempty"`
	// Disposition is empty when admission is unresolved. That is a third
	// answer, not a quiet "admitted".
	Disposition          string   `json:"disposition,omitempty"`
	BaselineDisposition  string   `json:"baseline_disposition,omitempty"`
	BaselineReasons      []string `json:"baseline_reasons,omitempty"`
	AppliedPolicyEventID string   `json:"applied_policy_event_id,omitempty"`

	LinkedTask  string `json:"linked_task,omitempty"`
	MergedInto  string `json:"merged_into,omitempty"`
	SnoozeUntil int64  `json:"snooze_until,omitempty"`
	RouteQueue  string `json:"route_queue,omitempty"`

	// ObservedFrontier is what the next decision must extend. It is returned so
	// a triager can write one without guessing, and it is the observed rather
	// than the applied head for the reason the contract gives: parenting onto
	// the applied head alone forks past a branch this workspace has merely
	// failed to resolve.
	ObservedFrontier       []string `json:"observed_frontier,omitempty"`
	ObservedFrontierDigest string   `json:"observed_frontier_digest"`
	AppliedFrontier        []string `json:"applied_frontier,omitempty"`
	PendingEventIDs        []string `json:"pending_event_ids,omitempty"`

	SLA intake.SLAStatus `json:"sla"`
	// RespondBreached and ResolveBreached are computed at read time against the
	// instant of this read. They are not stored, because a stored answer would
	// be wrong a moment later and would make two rebuilds of one corpus differ.
	RespondBreached bool `json:"respond_breached,omitempty"`
	ResolveBreached bool `json:"resolve_breached,omitempty"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// IntakeListResult is the shape `intake/list` returns.
type IntakeListResult struct {
	Repository string       `json:"repository"`
	Authority  string       `json:"authority"`
	Intakes    []IntakeView `json:"intakes"`
}

// IntakeShowResult is the shape `intake/show` returns.
type IntakeShowResult struct {
	Repository string      `json:"repository"`
	Authority  string      `json:"authority"`
	Found      bool        `json:"found"`
	Intake     *IntakeView `json:"intake,omitempty"`
}

// NewIntakeView projects one stored record for a reader.
func NewIntakeView(record indexstore.IntakeTriageRecord, at time.Time) IntakeView {
	view := IntakeView{
		Coordinate: record.Coordinate, Repository: record.Key.Repository,
		Submitter: record.Key.Submitter, IntakeID: record.Key.IntakeID,
		HasRequest: record.HasRequest, CurrentEventID: record.CurrentEventID,
		SubmittedAt: record.SubmittedAt,
		Title:       record.Title, Source: string(record.Source),
		State: string(record.State), StateEventID: record.StateEventID,
		Disposition: string(record.Disposition), BaselineDisposition: string(record.BaselineDisposition),
		AppliedPolicyEventID: record.AppliedPolicyEventID,
		LinkedTask:           record.LinkedTask, SnoozeUntil: record.SnoozeUntil,
		ObservedFrontier: append([]string(nil), record.ObservedFrontier...),
		AppliedFrontier:  append([]string(nil), record.AppliedFrontier...),
		PendingEventIDs:  append([]string(nil), record.PendingEventIDs...),
		SLA:              record.SLA,
		Generation:       record.ProjectionGeneration,
		Completeness:     record.Completeness, Reason: record.Reason,
	}
	view.ObservedFrontierDigest = protocol.FrontierDigest(record.ObservedFrontier)
	for _, reason := range record.BaselineReasons {
		view.BaselineReasons = append(view.BaselineReasons, string(reason))
	}
	if target := record.MergeTarget; target != nil {
		if target.Type == protocol.IntakeMergeIntoIntake {
			view.MergedInto = target.Intake
		} else {
			view.MergedInto = target.Task
		}
	}
	if target := record.RouteTarget; target != nil {
		view.RouteQueue = target.Queue
	}
	instant := at.UTC().Unix()
	view.RespondBreached = record.SLA.RespondBreachedAt(instant)
	view.ResolveBreached = record.SLA.ResolveBreachedAt(instant)
	return view
}

// dispatchIntakeQuery answers `intake/list` and `intake/show`.
func (h *Handler) dispatchIntakeQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, caller string, now time.Time) (any, error) {
	if h == nil || h.Intakes == nil {
		return nil, fmt.Errorf("intake projection is unavailable")
	}
	repository := strings.TrimSpace(stringParam(params, "repo_addr"))
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	rule, err := h.intakeReadRule(ctx, repository, caller, descriptor.Name, now)
	if err != nil {
		return nil, err
	}

	if descriptor.Name == "intake/show" {
		coordinate := strings.TrimSpace(stringParam(params, "intake"))
		if coordinate == "" {
			return nil, fmt.Errorf("intake is required")
		}
		record, found, err := h.Intakes.LoadIntakeTriage(ctx, repository, coordinate)
		if err != nil {
			return nil, err
		}
		result := IntakeShowResult{Repository: repository, Authority: string(rule.Authority)}
		if !found || !intakeVisible(rule, record) {
			// An invisible intake and a nonexistent one have the same shape.
			// Telling a caller that a request exists but is not for their eyes
			// is itself the disclosure the rule exists to avoid.
			return result, nil
		}
		view := NewIntakeView(record, now)
		result.Found, result.Intake = true, &view
		if err := requireCompleteIntakeEvidence(view, allowIncomplete); err != nil {
			return result, err
		}
		return result, nil
	}

	query, err := intakeListQuery(params, repository, rule)
	if err != nil {
		return nil, err
	}
	records, err := h.Intakes.ListIntakeTriage(ctx, query)
	if err != nil {
		return nil, err
	}
	result := IntakeListResult{Repository: repository, Authority: string(rule.Authority), Intakes: []IntakeView{}}
	for _, record := range records {
		if !intakeVisible(rule, record) {
			continue
		}
		view := NewIntakeView(record, now)
		result.Intakes = append(result.Intakes, view)
		if err := requireCompleteIntakeEvidence(view, allowIncomplete); err != nil {
			return result, err
		}
	}
	return result, nil
}

// intakeReadAuthority is the resolved read authority of one caller. It mirrors
// the coordination package's rule; the two are the same decision made where the
// caller identity is.
type intakeReadAuthority string

const (
	intakeReadOrdinary intakeReadAuthority = "ordinary"
	intakeReadTriager  intakeReadAuthority = "triager"
)

type intakeReadRule struct {
	Authority intakeReadAuthority
	Caller    string
}

// intakeReadRule decides what one authenticated caller may see.
//
// The caller is the verified signer of the request, never a parameter: a
// `submitter=<pubkey>` argument would let anybody read anybody's quarantine by
// asking politely. An unresolvable authority narrows what somebody sees rather
// than widening it.
func (h *Handler) intakeReadRule(ctx context.Context, repository, caller, method string, now time.Time) (intakeReadRule, error) {
	signer := strings.ToLower(strings.TrimSpace(caller))
	rule := intakeReadRule{Authority: intakeReadOrdinary, Caller: signer}
	if signer == "" {
		return rule, nil
	}
	if owner, err := protocol.RepositoryCoordinateOwner(repository); err == nil && owner == signer {
		rule.Authority = intakeReadTriager
		return rule, nil
	}
	if h.authorizationMode() != AuthorizationModeSignedGrants || h.SignedPermissions == nil {
		// Without signed grant evidence there is nothing to prove a triager
		// role with, so the ordinary rule governs -- the same way every other
		// team-scoped read behaves in legacy mode.
		return rule, nil
	}
	decision, err := h.SignedPermissions.Resolve(ctx, teampolicy.PermissionRequest{
		// The method actually being served, not a stand-in: a grant may scope
		// one read and not the other, and asking about the wrong one would let
		// a narrow grant answer a broad question.
		Repository: repository, Signer: signer, CommandAt: now.UTC().Unix(), Method: method,
		// A live read served now, checked against the clock.
		Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		return rule, nil
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return rule, nil
	}
	for _, role := range decision.EffectiveRoles {
		if role == protocol.GrantRoleTriager {
			rule.Authority = intakeReadTriager
			break
		}
	}
	return rule, nil
}

// intakeVisible applies the read rule to one record.
func intakeVisible(rule intakeReadRule, record indexstore.IntakeTriageRecord) bool {
	if rule.Authority == intakeReadTriager {
		return true
	}
	// A submitter always sees their own, whatever its disposition. Without that
	// a quarantine is a black hole: an outside contributor files a request,
	// nothing happens, and there is no way to learn whether it was refused or
	// merely unread.
	if rule.Caller != "" && rule.Caller == record.Key.Submitter {
		return true
	}
	if record.Disposition != protocol.IntakeDispositionAdmitted {
		return false
	}
	// Being admitted is not enough on its own: an "admitted" that rests on
	// neither a triager's decision nor a resolved baseline is the index not
	// knowing either way.
	return record.DispositionEventID != "" || record.EvidenceCompleteness.AdmissionResolved
}

// intakeListQuery builds the single store query one rule permits.
func intakeListQuery(params map[string]any, repository string, rule intakeReadRule) (indexstore.IntakeRequestQuery, error) {
	query := indexstore.IntakeRequestQuery{
		Repository: repository, Disposition: indexstore.IntakeDispositionFilterAdmitted,
	}
	if rule.Authority == intakeReadTriager {
		query.Disposition = indexstore.IntakeDispositionFilterAll
	} else if rule.Caller != "" {
		// One predicate, applied before ordering and limiting. Two queries
		// would each apply their own limit and leak the withheld population
		// through their own totals.
		query.OrSubmitter = rule.Caller
	}
	if raw := strings.TrimSpace(stringParam(params, "disposition")); raw != "" {
		requested := indexstore.IntakeDispositionFilter(raw)
		if !requested.Valid() {
			return indexstore.IntakeRequestQuery{}, fmt.Errorf("disposition must be admitted, quarantined, or all")
		}
		// An explicit filter means what it says. The default union -- admitted
		// plus the caller's own -- is a visibility rule, not a filter, so an
		// explicit `admitted` must not quietly keep returning the caller's own
		// quarantined rows, and an explicit `quarantined` must not be refused
		// to somebody asking only about their own.
		query.Disposition, query.OrSubmitter = requested, ""
		if rule.Authority != intakeReadTriager {
			switch requested {
			case indexstore.IntakeDispositionFilterAdmitted:
			case indexstore.IntakeDispositionFilterQuarantined, indexstore.IntakeDispositionFilterAll:
				if rule.Caller == "" {
					return indexstore.IntakeRequestQuery{}, fmt.Errorf("listing %s intake requires triager authority", requested)
				}
				// Narrowed to their own: a caller may always ask what became of
				// what they submitted, and never what became of anybody else's.
				query.Submitter = rule.Caller
			}
		}
	}
	if raw := strings.TrimSpace(stringParam(params, "state")); raw != "" {
		state := protocol.IntakeStateV1(raw)
		if !state.Valid() {
			return indexstore.IntakeRequestQuery{}, fmt.Errorf("unknown intake state %q", raw)
		}
		query.State = state
	}
	if raw := strings.TrimSpace(stringParam(params, "submitter")); raw != "" {
		requested := strings.ToLower(raw)
		if query.Submitter != "" && query.Submitter != requested {
			return indexstore.IntakeRequestQuery{}, fmt.Errorf("listing another submitter's %s intake requires triager authority", query.Disposition)
		}
		// A submitter filter narrows a listing; it never grants access to
		// somebody else's quarantine, because the disposition predicate above
		// already decided that.
		query.Submitter = requested
	}
	if raw := strings.TrimSpace(stringParam(params, "linked_task")); raw != "" {
		query.LinkedTask = strings.TrimPrefix(raw, "task:")
	}
	if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			return indexstore.IntakeRequestQuery{}, fmt.Errorf("limit must be a positive integer")
		}
		query.Limit = limit
	}
	if err := query.Validate(); err != nil {
		return indexstore.IntakeRequestQuery{}, err
	}
	return query, nil
}

// requireCompleteIntakeEvidence fails closed on unqualified evidence.
func requireCompleteIntakeEvidence(view IntakeView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("intake %s evidence is %s: %s", view.Coordinate, view.Completeness, view.Reason)
}
