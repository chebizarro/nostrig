package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// DashboardKey is the logical identity of one dashboard projection: the
// repository it is anchored in, the scope token it is addressed at, and the
// composed entity id — exactly the components a kind-30910 `d` value is built
// from, minus the author, for the same reason SavedViewKey is: two roots
// signed by different authors for one identity resolve to one row, which is
// what a relay would do with them.
type DashboardKey struct {
	Repository string `json:"repository"`
	ScopeToken string `json:"scope_token"`
	// EntityID is the composed `<scope>.<dashboard-id>`.
	EntityID string `json:"entity_id"`
}

// DashboardKeyForCoordinate derives the projection key a stable dashboard
// coordinate resolves under.
func DashboardKeyForCoordinate(coordinate string) (DashboardKey, error) {
	_, scope, scopeToken, repository, _, id, err := protocol.ParseDashboardCoordinate(coordinate)
	if err != nil {
		return DashboardKey{}, err
	}
	entityID, err := protocol.DashboardEntityID(scope, id)
	if err != nil {
		return DashboardKey{}, err
	}
	return DashboardKey{Repository: repository, ScopeToken: scopeToken, EntityID: entityID}, nil
}

// DashboardRecord is the generation-scoped projection of one caller-signed
// dashboard revision.
type DashboardRecord struct {
	Key                             DashboardKey         `json:"key"`
	Coordinate                      string               `json:"coordinate"`
	ProjectionGeneration            string               `json:"projection_generation"`
	Dashboard                       protocol.DashboardV1 `json:"dashboard"`
	DashboardJSON                   json.RawMessage      `json:"dashboard_json"`
	EventID                         string               `json:"event_id"`
	PreviousEventID                 string               `json:"previous_event_id,omitempty"`
	Author                          string               `json:"author"`
	CreatedAt                       int64                `json:"created_at"`
	Policy                          string               `json:"policy"`
	PolicyEventID                   string               `json:"policy_event_id"`
	CanonicalDataDigest             string               `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string               `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness         `json:"completeness"`
	Reason                          ReasonCode           `json:"reason,omitempty"`
	ProjectionDigest                string               `json:"projection_digest"`
	RowRevision                     uint64               `json:"row_revision"`
}

// Deleted reports whether the projected revision is the terminal tombstone.
func (r DashboardRecord) Deleted() bool { return r.Dashboard.Deleted() }

// DashboardQuery selects projected dashboards or retained revisions.
type DashboardQuery struct {
	Repository string             `json:"repository"`
	ScopeToken string             `json:"scope_token,omitempty"`
	Scope      protocol.ViewScope `json:"scope,omitempty"`
	// Owner restricts to one root principal. It is a listing filter, never an
	// authorization: visibility is decided above this layer.
	Owner      string `json:"owner,omitempty"`
	Team       string `json:"team,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	// IncludeDeleted admits tombstones, which stay readable so a caller
	// holding a stale coordinate can learn the identity is spent.
	IncludeDeleted bool `json:"include_deleted,omitempty"`
	Limit          int  `json:"limit,omitempty"`
}

// CanonicalDashboardRecord validates and normalizes one dashboard row. The
// typed payload, its canonical JSON, the stable coordinate, and the
// projection key must all describe one dashboard; a row that disagrees with
// itself is refused rather than stored.
func CanonicalDashboardRecord(input DashboardRecord) (DashboardRecord, error) {
	out := input
	canonical, err := protocol.CanonicalDashboardV1(input.Dashboard)
	if err != nil {
		return DashboardRecord{}, err
	}
	key, err := DashboardKeyForCoordinate(canonical.DashboardCoordinate)
	if err != nil {
		return DashboardRecord{}, err
	}
	if key != input.Key {
		return DashboardRecord{}, fmt.Errorf("dashboard identity does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return DashboardRecord{}, fmt.Errorf("dashboard repository does not match projection key")
	}
	if canonical.ScopeToken != input.Key.ScopeToken {
		return DashboardRecord{}, fmt.Errorf("dashboard scope token does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.DashboardCoordinate {
		return DashboardRecord{}, fmt.Errorf("dashboard coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.DashboardCoordinate
	if !lowerHexEventID(input.EventID) {
		return DashboardRecord{}, fmt.Errorf("dashboard event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return DashboardRecord{}, fmt.Errorf("dashboard previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return DashboardRecord{}, fmt.Errorf("dashboard policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return DashboardRecord{}, fmt.Errorf("dashboard policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Dashboard = canonical
	if out.DashboardJSON, err = canonicalPayloadJSON(canonical, input.DashboardJSON, "dashboard"); err != nil {
		return DashboardRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.DashboardJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	deleted := "0"
	if canonical.Deleted() {
		deleted = "1"
	}
	out.ProjectionDigest = teamPolicyDigest("dashboard", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"scope=" + string(canonical.Scope),
			"owner=" + canonical.Owner,
			"team=" + canonical.Team,
			"visibility=" + string(canonical.Visibility),
			"action=" + string(canonical.Action),
			"deleted=" + deleted,
			"widgets=" + fmt.Sprintf("%d", len(canonical.Widgets)),
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy. Callers of a read transaction must never be
// able to mutate projected state through a returned slice or pointer.
func (r DashboardRecord) Clone() DashboardRecord {
	out := r
	out.DashboardJSON = append(json.RawMessage(nil), r.DashboardJSON...)
	out.Dashboard = cloneDashboard(r.Dashboard)
	return out
}

// cloneDashboard deep-copies the widget list and each widget's optional
// window, so a reader cannot edit a projected question in place.
func cloneDashboard(in protocol.DashboardV1) protocol.DashboardV1 {
	out := in
	if in.Widgets != nil {
		out.Widgets = make([]protocol.DashboardWidgetV1, len(in.Widgets))
		for index, widget := range in.Widgets {
			cloned := widget
			if widget.Question.Window != nil {
				window := *widget.Question.Window
				cloned.Question.Window = &window
			}
			out.Widgets[index] = cloned
		}
	}
	return out
}
