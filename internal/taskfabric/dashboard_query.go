package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// Stable dashboard read schemas.
const (
	DashboardListSchema = "manifest.dashboard-list.v1"
	DashboardReadSchema = "manifest.dashboard-get.v1"
)

// DashboardView is the projected dashboard a reader needs, with the evidence
// that projection rests on.
type DashboardView struct {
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
	Action          protocol.DashboardRevisionAction `json:"action"`
	Deleted         bool                             `json:"deleted"`
	WidgetCount     int                              `json:"widget_count"`
	EventID         string                           `json:"event_id"`
	PreviousEventID string                           `json:"previous_event_id,omitempty"`
	Author          string                           `json:"author"`
	CreatedAt       int64                            `json:"created_at"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// Definition is the complete signed payload: the questions themselves, not
	// a rendering of them.
	Definition protocol.DashboardV1 `json:"definition"`
}

// NewDashboardView renders one projected record.
func NewDashboardView(record indexstore.DashboardRecord) DashboardView {
	payload := record.Clone().Dashboard
	return DashboardView{
		Coordinate: record.Coordinate, ID: payload.ID, Repository: payload.Repository,
		Scope: payload.Scope, ScopeToken: payload.ScopeToken, Team: payload.Team,
		Visibility: payload.Visibility, Owner: payload.Owner, Name: payload.Name,
		Description: payload.Description, Action: payload.Action,
		Deleted: payload.Deleted(), WidgetCount: len(payload.Widgets),
		EventID: record.EventID, PreviousEventID: record.PreviousEventID,
		Author: record.Author, CreatedAt: record.CreatedAt,
		Generation: record.ProjectionGeneration, Completeness: record.Completeness,
		Reason: record.Reason, Definition: payload,
	}
}

// DashboardListResult is the stable result of one listing.
type DashboardListResult struct {
	Schema     string          `json:"schema"`
	Repository string          `json:"repository"`
	Scope      string          `json:"scope,omitempty"`
	Dashboards []DashboardView `json:"dashboards"`
}

// DashboardReadResult is the stable result of one read.
type DashboardReadResult struct {
	Schema     string         `json:"schema"`
	Repository string         `json:"repository"`
	Coordinate string         `json:"coordinate"`
	Found      bool           `json:"found"`
	Dashboard  *DashboardView `json:"dashboard,omitempty"`
}

// dashboardMethodActions is the exact signed action each command accepts, the
// wire-level half of the rule the preparer enforces.
var dashboardMethodActions = map[string]protocol.DashboardRevisionAction{
	"dashboard/create": protocol.DashboardActionCreate,
	"dashboard/update": protocol.DashboardActionUpdate,
	"dashboard/delete": protocol.DashboardActionDelete,
}

func requireDashboardMethodScope(method string, payload protocol.DashboardV1) error {
	want, ok := dashboardMethodActions[method]
	if !ok {
		return fmt.Errorf("method %s has no dashboard action", method)
	}
	if payload.Action != want {
		return fmt.Errorf("%s requires a %q revision, got %q", method, want, payload.Action)
	}
	return nil
}

// dashboardResourceTeam reports the team a dashboard command acts on, so a
// grant scoped to one team resolves against the team actually named.
func dashboardResourceTeam(method string, params map[string]any, repository string) (string, bool) {
	descriptor, ok := methodDescriptor(method)
	if !ok || descriptor.Resource != ResourceDashboard {
		return "", false
	}
	if descriptor.Mutation == MutationDashboard {
		event, err := decodeSignedEventParam(params, "dashboard_event")
		if err != nil {
			return "", false
		}
		_, payload, err := validateDashboardEntity(*event)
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

// dashboardVisibilityScanLimit bounds how many projected dashboards one
// listing may scan while filtering for visibility, exactly as the saved-view
// listing bounds its scan.
const dashboardVisibilityScanLimit = 10_000

// dashboardVisible applies the saved-view visibility precedent: a personal
// dashboard is its owner's alone; a team dashboard needs team read authority
// under signed grants; a repository dashboard is repository-visible.
func (h *Handler) dashboardVisible(ctx context.Context, caller string, record indexstore.DashboardRecord, now time.Time) (bool, error) {
	signer := strings.ToLower(strings.TrimSpace(caller))
	switch record.Dashboard.Scope {
	case protocol.ViewScopePersonal:
		return signer != "" && signer == record.Dashboard.Owner, nil
	case protocol.ViewScopeTeam:
		if h.authorizationMode() != AuthorizationModeSignedGrants || h.SignedPermissions == nil {
			return true, nil
		}
		if signer == record.Dashboard.Owner {
			return true, nil
		}
		decision, err := h.SignedPermissions.Resolve(ctx, teampolicy.PermissionRequest{
			Repository: record.Key.Repository, Signer: signer, CommandAt: now.UTC().Unix(),
			// A live visibility question about a read being served now.
			Check: teampolicy.AuthorityCheckDispatchLive,
			Team:  record.Dashboard.Team, Method: "dashboard/get",
		})
		if err != nil {
			return false, err
		}
		return decision.Resolution == indexstore.AuthorizationAllowed, nil
	default:
		return true, nil
	}
}

// dashboardListQuery builds the store query one listing runs and, separately,
// the page size the caller asked for — two different numbers for the same
// reason the saved-view listing keeps them apart: rows the caller may not see
// must not consume the caller's page.
func dashboardListQuery(params map[string]any, repository string) (indexstore.DashboardQuery, int, error) {
	query := indexstore.DashboardQuery{
		Repository: repository, IncludeDeleted: boolParam(params, "include_deleted"),
		Limit: dashboardVisibilityScanLimit,
	}
	requested := 0
	if raw := strings.TrimSpace(stringParam(params, "scope")); raw != "" {
		scope := protocol.ViewScope(raw)
		if !scope.Valid() {
			return indexstore.DashboardQuery{}, 0, fmt.Errorf("scope must be personal, team, or repository")
		}
		query.Scope = scope
	}
	if team := strings.TrimSpace(stringParam(params, "team")); team != "" {
		anchor, err := protocol.TeamAnchorRepository(team)
		if err != nil || anchor != repository {
			return indexstore.DashboardQuery{}, 0, fmt.Errorf("team is not anchored in repository %s", repository)
		}
		query.Team, query.ScopeToken = team, team
	}
	if owner := strings.TrimSpace(stringParam(params, "owner")); owner != "" {
		query.Owner = owner
	}
	if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			return indexstore.DashboardQuery{}, 0, fmt.Errorf("limit must be a positive integer")
		}
		requested = parsed
	}
	return query, requested, nil
}

// resolveDashboard loads one dashboard the caller may see: the projection by
// coordinate, or one exact retained revision by event id.
func (h *Handler) resolveDashboard(ctx context.Context, repository string, params map[string]any, caller string, now time.Time) (indexstore.DashboardRecord, bool, error) {
	coordinate := strings.TrimSpace(stringParam(params, "dashboard"))
	if coordinate == "" {
		return indexstore.DashboardRecord{}, false, fmt.Errorf("dashboard coordinate is required")
	}
	var record indexstore.DashboardRecord
	var found bool
	var err error
	if eventID := strings.TrimSpace(stringParam(params, "event_id")); eventID != "" {
		record, found, err = h.Dashboards.LoadDashboardRevision(ctx, repository, eventID)
		if err != nil {
			return indexstore.DashboardRecord{}, false, err
		}
		if found && record.Coordinate != coordinate {
			return indexstore.DashboardRecord{}, false, fmt.Errorf("revision %s does not belong to dashboard %s", eventID, coordinate)
		}
	} else {
		record, found, err = h.Dashboards.LoadDashboard(ctx, repository, coordinate)
		if err != nil {
			return indexstore.DashboardRecord{}, false, err
		}
	}
	if !found {
		return indexstore.DashboardRecord{}, false, nil
	}
	visible, err := h.dashboardVisible(ctx, caller, record, now)
	if err != nil {
		return indexstore.DashboardRecord{}, false, err
	}
	if !visible {
		// Invisible and absent are deliberately the same answer: a personal
		// dashboard's existence is itself its owner's.
		return indexstore.DashboardRecord{}, false, nil
	}
	return record, true, nil
}

// dispatchDashboardQuery answers the read half of the dashboard surface from
// the local projection. Reads never publish and never sign.
func (h *Handler) dispatchDashboardQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, caller string, now time.Time) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	if h == nil || h.Dashboards == nil {
		// A nil reader refuses rather than reporting an empty list: "this
		// repository has no dashboards" and "this deployment does not index
		// them" are different answers.
		return nil, fmt.Errorf("dashboard projection is unavailable")
	}

	switch descriptor.Name {
	case "dashboard/list":
		query, requested, err := dashboardListQuery(params, repository)
		if err != nil {
			return nil, err
		}
		records, err := h.Dashboards.ListDashboards(ctx, query)
		if err != nil {
			return nil, err
		}
		result := DashboardListResult{
			Schema: DashboardListSchema, Repository: repository, Scope: string(query.Scope),
			Dashboards: make([]DashboardView, 0, len(records)),
		}
		for _, record := range records {
			visible, err := h.dashboardVisible(ctx, caller, record, now)
			if err != nil {
				return nil, err
			}
			if !visible {
				// Filtered before returning: the number of rows must not
				// disclose that somebody else's personal dashboards exist.
				continue
			}
			if requested > 0 && len(result.Dashboards) == requested {
				break
			}
			result.Dashboards = append(result.Dashboards, NewDashboardView(record))
		}
		if len(records) >= dashboardVisibilityScanLimit && (requested == 0 || len(result.Dashboards) < requested) {
			return nil, fmt.Errorf("%w: dashboard listing scanned %d records without filling the requested page; narrow the query with scope, team, or owner",
				indexstore.ErrHygieneScanLimit, len(records))
		}
		return result, nil
	case "dashboard/get":
		record, found, err := h.resolveDashboard(ctx, repository, params, caller, now)
		if err != nil {
			return nil, err
		}
		result := DashboardReadResult{Schema: DashboardReadSchema, Repository: repository,
			Coordinate: strings.TrimSpace(stringParam(params, "dashboard")), Found: found}
		if !found {
			return result, nil
		}
		view := NewDashboardView(record)
		result.Dashboard = &view
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported dashboard query %q", descriptor.Name)
	}
}
