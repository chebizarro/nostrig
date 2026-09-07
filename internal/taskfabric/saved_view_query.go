package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

// Stable saved-view read schemas.
const (
	SavedViewListSchema = "manifest.view-list.v1"
	SavedViewReadSchema = "manifest.view-get.v1"
	SavedViewRunSchema  = "manifest.view-run.v1"
)

// SavedViewRunService executes one authorized view revision against the local
// index. It is an interface so a deployment that does not index tasks has
// nothing to attach, and a nil runner refuses instead of reporting no matches.
type SavedViewRunService interface {
	Run(ctx context.Context, request viewquery.RunRequest) (viewquery.RunResult, error)
}

// SavedViewDeltaService derives membership evidence between two generations. It
// is separate from the run service because it answers a different question for
// a different consumer: a run tells a person what a view contains now, a delta
// tells the notification workstream what changed.
type SavedViewDeltaService interface {
	MembershipDelta(ctx context.Context, request viewquery.DeltaRequest) (savedview.MembershipDelta, error)
}

// SavedViewView is the projected view a reader needs, with the evidence that
// projection rests on. Completeness travels with the view rather than beside it
// so a caller cannot render it and forget the qualification.
type SavedViewView struct {
	Coordinate      string                           `json:"coordinate"`
	ID              string                           `json:"id"`
	Repository      string                           `json:"repository"`
	Scope           protocol.ViewScope               `json:"scope"`
	ScopeToken      string                           `json:"scope_token"`
	Team            string                           `json:"team,omitempty"`
	Visibility      protocol.ViewVisibility          `json:"visibility"`
	Owner           string                           `json:"owner"`
	Name            string                           `json:"name"`
	Description     string                           `json:"description,omitempty"`
	TimeZone        string                           `json:"time_zone"`
	Action          protocol.SavedViewRevisionAction `json:"action"`
	Deleted         bool                             `json:"deleted"`
	EventID         string                           `json:"event_id"`
	PreviousEventID string                           `json:"previous_event_id,omitempty"`
	Author          string                           `json:"author"`
	CreatedAt       int64                            `json:"created_at"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// Definition is the complete signed payload. A relay-direct client needs the
	// AST itself, not a rendering of it, which is why the whole thing travels.
	Definition protocol.SavedViewV1 `json:"definition"`
}

// NewSavedViewView renders one projected record.
func NewSavedViewView(record indexstore.SavedViewRecord) SavedViewView {
	payload := record.Clone().View
	return SavedViewView{
		Coordinate: record.Coordinate, ID: payload.ID, Repository: payload.Repository,
		Scope: payload.Scope, ScopeToken: payload.ScopeToken, Team: payload.Team,
		Visibility: payload.Visibility, Owner: payload.Owner, Name: payload.Name,
		Description: payload.Description, TimeZone: payload.TimeZone, Action: payload.Action,
		Deleted: payload.Deleted(), EventID: record.EventID, PreviousEventID: record.PreviousEventID,
		Author: record.Author, CreatedAt: record.CreatedAt,
		Generation: record.ProjectionGeneration, Completeness: record.Completeness,
		Reason: record.Reason, Definition: payload,
	}
}

// SavedViewListResult is the stable result of one listing.
type SavedViewListResult struct {
	Schema     string          `json:"schema"`
	Repository string          `json:"repository"`
	Scope      string          `json:"scope,omitempty"`
	Views      []SavedViewView `json:"views"`
}

// SavedViewReadResult is the stable result of one read.
type SavedViewReadResult struct {
	Schema     string         `json:"schema"`
	Repository string         `json:"repository"`
	Coordinate string         `json:"coordinate"`
	Found      bool           `json:"found"`
	View       *SavedViewView `json:"view,omitempty"`
}

// SavedViewRunMatch is one matched task as a run reports it.
type SavedViewRunMatch struct {
	TaskID        string   `json:"task_id"`
	Score         int64    `json:"score,omitempty"`
	MatchedFields []string `json:"matched_fields,omitempty"`
	Snippet       string   `json:"snippet,omitempty"`
	GroupKeys     []string `json:"group_keys,omitempty"`
}

// SavedViewRunResult is the stable result of one run.
//
// Everything a reader needs to decide whether to trust the answer is here: the
// exact revision evaluated, the generation it was evaluated against, the path
// that produced it, and the evidence digests that make two runs comparable
// across processes -- and across implementations.
type SavedViewRunResult struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Coordinate string `json:"coordinate"`
	// ViewEventID is the exact revision answered. A run never answers "the
	// current view" without saying which revision that was.
	ViewEventID string `json:"view_event_id"`
	Generation  string `json:"generation"`
	EvaluatedAt int64  `json:"evaluated_at"`
	TimeZone    string `json:"time_zone"`

	Path RunPathName `json:"path"`
	// PathReason explains why the reference path was taken, when it was.
	PathReason string `json:"path_reason,omitempty"`
	// Capability and PlanReasons report how much of the filter the index could
	// express. They are reported even when the answer is exact, because "the
	// index answered this" and "the index could not" are different operational
	// facts about the same result.
	Capability  string   `json:"capability"`
	PlanReasons []string `json:"plan_reasons,omitempty"`

	Complete          bool     `json:"complete"`
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
	TaskCount         int      `json:"task_count"`
	CandidateCount    int      `json:"candidate_count"`
	MatchCount        int      `json:"match_count"`
	UnknownCount      int      `json:"unknown_count"`
	Truncated         bool     `json:"truncated,omitempty"`

	Matches        []SavedViewRunMatch `json:"matches"`
	Groups         []savedview.Group   `json:"groups,omitempty"`
	UnknownTaskIDs []string            `json:"unknown_task_ids,omitempty"`

	ViewDigest   string `json:"view_digest"`
	InputDigest  string `json:"input_digest"`
	ResultDigest string `json:"result_digest"`
}

// RunPathName is the wire spelling of the path a run took.
type RunPathName string

// savedViewMethodActions is the exact signed action each command accepts. It is
// the wire-level half of the same rule the preparer enforces: the two are
// separate because authorization runs before preparation, and a method scope
// checked after the payload had already been prepared would be checked too late
// to mean anything.
var savedViewMethodActions = map[string]protocol.SavedViewRevisionAction{
	"view/create": protocol.SavedViewActionCreate,
	"view/share":  protocol.SavedViewActionShare,
	"view/update": protocol.SavedViewActionUpdate,
	"view/delete": protocol.SavedViewActionDelete,
}

func requireSavedViewMethodScope(method string, payload protocol.SavedViewV1) error {
	want, ok := savedViewMethodActions[method]
	if !ok {
		return fmt.Errorf("method %s has no saved view action", method)
	}
	if payload.Action != want {
		return fmt.Errorf("%s requires a %q revision, got %q", method, want, payload.Action)
	}
	// A create opens a personal view and a share opens a shared one. The
	// contract already refuses the other combinations, so this only has to stop
	// the two roots from being interchangeable.
	if want == protocol.SavedViewActionCreate && payload.Scope != protocol.ViewScopePersonal {
		return fmt.Errorf("view/create publishes a personal view; use view/share for a %s view", payload.Scope)
	}
	if want == protocol.SavedViewActionShare && payload.Scope == protocol.ViewScopePersonal {
		return fmt.Errorf("view/share publishes a team or repository view; use view/create for a personal one")
	}
	return nil
}

var viewIntentMethodActions = map[string]protocol.ViewIntentAction{
	"view/favorite":    protocol.ViewIntentFavorite,
	"view/unfavorite":  protocol.ViewIntentUnfavorite,
	"view/subscribe":   protocol.ViewIntentSubscribe,
	"view/unsubscribe": protocol.ViewIntentUnsubscribe,
}

func requireViewIntentMethodScope(method string, payload protocol.ViewUserIntentV1) error {
	want, ok := viewIntentMethodActions[method]
	if !ok {
		return fmt.Errorf("method %s has no view intent action", method)
	}
	if payload.Action != want {
		return fmt.Errorf("%s requires a %q intent, got %q", method, want, payload.Action)
	}
	return nil
}

// savedViewResourceTeam reports the team a view command acts on, so a grant
// scoped to one team is resolved against the team actually named rather than
// against the repository as a whole. A personal or repository view names none.
func savedViewResourceTeam(method string, params map[string]any, repository string) (string, bool) {
	descriptor, ok := methodDescriptor(method)
	if !ok || descriptor.Resource != ResourceSavedView {
		return "", false
	}
	if descriptor.Mutation == MutationSavedView {
		event, err := decodeSignedEventParam(params, "view_event")
		if err != nil {
			return "", false
		}
		_, payload, err := validateSavedViewEntity(*event)
		if err != nil || payload.Repository != repository {
			return "", false
		}
		return payload.Team, true
	}
	if team := strings.TrimSpace(stringParam(params, "team")); team != "" {
		if anchor, err := protocol.TeamAnchorRepository(team); err == nil && anchor == repository {
			return team, true
		}
	}
	return "", false
}

// dispatchSavedViewQuery answers the read half of the saved-view surface from
// the local projection. Reads never publish and never sign, so they are routed
// directly rather than through durable execution.
func (h *Handler) dispatchSavedViewQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, caller string, now time.Time) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	if h == nil || h.SavedViews == nil {
		// A nil reader refuses rather than reporting an empty list: "this
		// repository has no saved views" and "this deployment does not index
		// them" are different answers.
		return nil, fmt.Errorf("saved view projection is unavailable")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")

	switch descriptor.Name {
	case "view/list":
		query, requested, err := savedViewListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		records, err := h.SavedViews.ListSavedViews(ctx, query)
		if err != nil {
			return nil, err
		}
		result := SavedViewListResult{
			Schema: SavedViewListSchema, Repository: repository, Scope: string(query.Scope),
			Views: make([]SavedViewView, 0, len(records)),
		}
		for _, record := range records {
			visible, err := h.savedViewVisible(ctx, caller, record, now)
			if err != nil {
				return nil, err
			}
			if !visible {
				// A listing filters before it returns rather than after: the
				// number of rows would otherwise disclose that somebody else's
				// personal views exist.
				continue
			}
			if requested > 0 && len(result.Views) == requested {
				// The requested limit is applied to what the caller may see,
				// never to what the store scanned. Passing it down as the SQL
				// LIMIT let invisible rows consume the caller's page: a listing
				// bounded at ten would return four, and the shortfall was
				// exactly a count of somebody else's personal views.
				break
			}
			view := NewSavedViewView(record)
			result.Views = append(result.Views, view)
			if err := requireCompleteSavedViewEvidence(view, allowIncomplete); err != nil {
				return result, err
			}
		}
		if len(records) >= savedViewVisibilityScanLimit && (requested == 0 || len(result.Views) < requested) {
			// The scan hit its bound before the visible page could be filled,
			// so this listing is a prefix of an unknown remainder. Returning it
			// as though it were the whole answer is the silent truncation the
			// bound exists to make visible.
			return nil, fmt.Errorf("%w: saved view listing scanned %d records without filling the requested page; narrow the query with scope, team, or owner",
				indexstore.ErrHygieneScanLimit, len(records))
		}
		return result, nil
	case "view/get":
		record, found, err := h.resolveSavedView(ctx, repository, params, caller, now)
		if err != nil {
			return nil, err
		}
		result := SavedViewReadResult{Schema: SavedViewReadSchema, Repository: repository,
			Coordinate: strings.TrimSpace(stringParam(params, "view")), Found: found}
		if !found {
			return result, nil
		}
		view := NewSavedViewView(record)
		result.View = &view
		if err := requireCompleteSavedViewEvidence(view, allowIncomplete); err != nil {
			return result, err
		}
		return result, nil
	case "view/run":
		return h.dispatchSavedViewRun(ctx, repository, params, caller, now, allowIncomplete)
	case "view/membership-delta":
		return h.dispatchSavedViewMembershipDelta(ctx, repository, params, caller, now)
	default:
		return nil, fmt.Errorf("unsupported saved view query %q", descriptor.Name)
	}
}

// dispatchSavedViewMembershipDelta derives entering/leaving evidence for one
// visible revision between two generations.
//
// This is the whole of what this workstream gives the notification service: two
// sorted task-ID sets, the evidence that makes them reproducible, and a digest.
// It sends nothing, queues nothing, and records no delivery. Whether anybody
// should be told about a task that entered a view is a question this method
// deliberately cannot answer.
func (h *Handler) dispatchSavedViewMembershipDelta(ctx context.Context, repository string, params map[string]any, caller string, now time.Time) (any, error) {
	if h.SavedViewDeltas == nil {
		return nil, fmt.Errorf("saved view membership evidence is unavailable")
	}
	record, found, err := h.resolveSavedView(ctx, repository, params, caller, now)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("saved view %s is not projected in repository %s", strings.TrimSpace(stringParam(params, "view")), repository)
	}
	if record.Deleted() {
		return nil, fmt.Errorf("saved view %s is deleted and has no membership", record.Coordinate)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		// A delta over a view whose own revision is unsettled could name tasks
		// as entering a question nobody has settled yet. There is no
		// allow_incomplete here on purpose: the consumer notifies people.
		return nil, fmt.Errorf("saved view %s evidence is %s: %s", record.Coordinate, record.Completeness, record.Reason)
	}
	fromAt, err := savedViewInstantParam(params, "from_at", now)
	if err != nil {
		return nil, err
	}
	toAt, err := savedViewInstantParam(params, "to_at", now)
	if err != nil {
		return nil, err
	}
	delta, err := h.SavedViewDeltas.MembershipDelta(ctx, viewquery.DeltaRequest{
		Repository: repository, View: record.View, ViewEventID: record.EventID,
		FromGeneration: strings.TrimSpace(stringParam(params, "from_generation")),
		ToGeneration:   strings.TrimSpace(stringParam(params, "to_generation")),
		FromAt:         fromAt, ToAt: toAt,
	})
	if err != nil {
		return nil, err
	}
	return delta, nil
}

// dispatchSavedViewRun evaluates one visible revision and reports its evidence.
func (h *Handler) dispatchSavedViewRun(ctx context.Context, repository string, params map[string]any, caller string, now time.Time, allowIncomplete bool) (any, error) {
	if h.SavedViewRuns == nil {
		return nil, fmt.Errorf("saved view execution is unavailable")
	}
	record, found, err := h.resolveSavedView(ctx, repository, params, caller, now)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("saved view %s is not projected in repository %s", strings.TrimSpace(stringParam(params, "view")), repository)
	}
	if record.Deleted() {
		return nil, fmt.Errorf("saved view %s is deleted and cannot be run", record.Coordinate)
	}
	if !allowIncomplete && record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("saved view %s evidence is %s: %s", record.Coordinate, record.Completeness, record.Reason)
	}
	at, err := savedViewEvaluationInstant(params, now)
	if err != nil {
		return nil, err
	}
	limit := 0
	if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed <= 0 {
			return nil, fmt.Errorf("limit must be a positive integer")
		}
		limit = parsed
	}
	run, err := h.SavedViewRuns.Run(ctx, viewquery.RunRequest{
		Repository: repository, View: record.View, ViewEventID: record.EventID,
		EvaluatedAt: at, Limit: limit, AllowIncomplete: allowIncomplete,
		ForceReference: boolParam(params, "reference"),
	})
	if err != nil {
		return nil, err
	}
	return newSavedViewRunResult(record, run), nil
}

func newSavedViewRunResult(record indexstore.SavedViewRecord, run viewquery.RunResult) SavedViewRunResult {
	evidence := run.Evaluation.Evidence
	result := SavedViewRunResult{
		Schema: SavedViewRunSchema, Repository: record.Key.Repository, Coordinate: record.Coordinate,
		ViewEventID: record.EventID, Generation: run.Generation, EvaluatedAt: evidence.EvaluatedAt,
		TimeZone: evidence.TimeZone, Path: RunPathName(run.Path), PathReason: run.PathReason,
		Capability: string(run.Plan.Capability), Complete: evidence.Complete,
		IncompleteReasons: append([]string(nil), evidence.IncompleteReasons...),
		TaskCount:         run.TaskCount, CandidateCount: run.Candidates,
		MatchCount: evidence.MatchCount, UnknownCount: evidence.UnknownCount,
		Truncated: run.Evaluation.Truncated, Groups: run.Evaluation.Groups,
		UnknownTaskIDs: append([]string(nil), run.Evaluation.UnknownTaskIDs...),
		ViewDigest:     evidence.ViewDigest, InputDigest: evidence.InputDigest,
		ResultDigest: evidence.ResultDigest,
		Matches:      make([]SavedViewRunMatch, 0, len(run.Evaluation.Matches)),
	}
	for _, reason := range run.Plan.Reasons {
		result.PlanReasons = append(result.PlanReasons, string(reason))
	}
	for _, match := range run.Evaluation.Matches {
		rendered := SavedViewRunMatch{
			TaskID: match.TaskID, Score: match.Score, Snippet: match.Snippet,
			GroupKeys: append([]string(nil), match.GroupKeys...),
		}
		for _, field := range match.MatchedFields {
			rendered.MatchedFields = append(rendered.MatchedFields, string(field))
		}
		result.Matches = append(result.Matches, rendered)
	}
	return result
}

// resolveSavedView loads the exact revision a read names and proves the caller
// may see it.
func (h *Handler) resolveSavedView(ctx context.Context, repository string, params map[string]any, caller string, now time.Time) (indexstore.SavedViewRecord, bool, error) {
	coordinate := strings.TrimSpace(stringParam(params, "view"))
	anchor, err := protocol.SavedViewCoordinateRepository(coordinate)
	if err != nil {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("view: %w", err)
	}
	if anchor != repository {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("saved view is not anchored in repository %s", repository)
	}
	var record indexstore.SavedViewRecord
	var found bool
	if eventID := strings.TrimSpace(stringParam(params, "event_id")); eventID != "" {
		record, found, err = h.SavedViews.LoadSavedViewRevision(ctx, repository, eventID)
		if err != nil {
			return indexstore.SavedViewRecord{}, false, err
		}
		if found && record.Coordinate != coordinate {
			// A pinned revision must belong to the view it was asked for, or a
			// caller could read any revision in the repository by naming a view
			// it can see.
			return indexstore.SavedViewRecord{}, false, fmt.Errorf("revision %s does not belong to saved view %s", eventID, coordinate)
		}
	} else {
		record, found, err = h.SavedViews.LoadSavedView(ctx, repository, coordinate)
		if err != nil {
			return indexstore.SavedViewRecord{}, false, err
		}
	}
	if !found {
		return indexstore.SavedViewRecord{}, false, nil
	}
	if record.Deleted() && !boolParam(params, "include_deleted") {
		return indexstore.SavedViewRecord{}, false, nil
	}
	visible, err := h.savedViewVisible(ctx, caller, record, now)
	if err != nil {
		return indexstore.SavedViewRecord{}, false, err
	}
	if !visible {
		// The refusal is deliberately the same shape as "not found": telling a
		// caller that a view exists but is not theirs is itself a disclosure.
		return indexstore.SavedViewRecord{}, false, nil
	}
	return record, true, nil
}

// savedViewVisible decides whether one caller may see one view.
//
// A personal view is visible to its owner and to nobody else, including the
// repository owner. That is the whole content of the word "personal" here: it
// is not encryption, it is the rule this service will not break.
//
// A team view is visible to a reader the team's own signed grants admit. When
// this service runs on the static ACL rather than on signed grants there is no
// team evidence to consult, so repository read authority governs, exactly as it
// does for every other team-scoped read in legacy mode.
func (h *Handler) savedViewVisible(ctx context.Context, caller string, record indexstore.SavedViewRecord, now time.Time) (bool, error) {
	signer := strings.ToLower(strings.TrimSpace(caller))
	switch record.View.Scope {
	case protocol.ViewScopePersonal:
		return signer != "" && signer == record.View.Owner, nil
	case protocol.ViewScopeTeam:
		if h.authorizationMode() != AuthorizationModeSignedGrants || h.SignedPermissions == nil {
			return true, nil
		}
		if signer == record.View.Owner {
			return true, nil
		}
		decision, err := h.SignedPermissions.Resolve(ctx, teampolicy.PermissionRequest{
			Repository: record.Key.Repository, Signer: signer, CommandAt: now.UTC().Unix(),
			// A live visibility question about a read being served now.
			Check: teampolicy.AuthorityCheckDispatchLive,
			Team:  record.View.Team, Method: "view/get",
		})
		if err != nil {
			return false, err
		}
		return decision.Resolution == indexstore.AuthorizationAllowed, nil
	default:
		return true, nil
	}
}

// savedViewVisibilityScanLimit bounds how many projected views one listing may
// scan while filtering for visibility. It is a scan bound rather than a page
// size: the page the caller asked for is applied to visible rows only.
const savedViewVisibilityScanLimit = 10_000

// savedViewListQuery builds the store query one listing runs and, separately,
// the page size the caller asked for.
//
// The two are deliberately different numbers. The store limit bounds the scan;
// the requested limit bounds what the caller is shown after the visibility rule
// has run. Collapsing them -- which is what this function used to do -- pushed
// the caller's page size into SQL, so rows the caller may not see were counted
// against the page before anybody checked whether they were visible.
func savedViewListQuery(params map[string]any, repository string) (indexstore.SavedViewQuery, int, error) {
	query := indexstore.SavedViewQuery{
		Repository: repository, IncludeDeleted: boolParam(params, "include_deleted"),
		Limit: savedViewVisibilityScanLimit,
	}
	requested := 0
	if raw := strings.TrimSpace(stringParam(params, "scope")); raw != "" {
		scope := protocol.ViewScope(raw)
		if !scope.Valid() {
			return indexstore.SavedViewQuery{}, 0, fmt.Errorf("scope must be personal, team, or repository")
		}
		query.Scope = scope
	}
	if team := strings.TrimSpace(stringParam(params, "team")); team != "" {
		anchor, err := protocol.TeamAnchorRepository(team)
		if err != nil || anchor != repository {
			return indexstore.SavedViewQuery{}, 0, fmt.Errorf("team is not anchored in repository %s", repository)
		}
		query.Team, query.ScopeToken = team, team
	}
	if owner := strings.TrimSpace(stringParam(params, "owner")); owner != "" {
		query.Owner = owner
	}
	if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return indexstore.SavedViewQuery{}, 0, fmt.Errorf("limit must be a positive integer")
		}
		if parsed > savedViewVisibilityScanLimit {
			return indexstore.SavedViewQuery{}, 0, fmt.Errorf("limit must not exceed %d", savedViewVisibilityScanLimit)
		}
		requested = parsed
	}
	return query, requested, nil
}

// savedViewEvaluationInstant reads the optional instant relative dates resolve
// against. It changes what a reader is told about today; it never changes
// canonical state, which is why it is a read parameter and not a signed field.
func savedViewEvaluationInstant(params map[string]any, now time.Time) (time.Time, error) {
	return savedViewInstantParam(params, "evaluation_at", now)
}

func savedViewInstantParam(params map[string]any, name string, now time.Time) (time.Time, error) {
	raw := strings.TrimSpace(stringParam(params, name))
	if raw == "" {
		return now.UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 instant", name)
	}
	return parsed.UTC(), nil
}

func requireCompleteSavedViewEvidence(view SavedViewView, allowIncomplete bool) error {
	if allowIncomplete || view.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("saved view %s evidence is %s: %s", view.Coordinate, view.Completeness, view.Reason)
}
