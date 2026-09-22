package protocol

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// A dashboard is signed state that stores QUESTIONS, never answers: a named,
// ordered list of widgets, each pairing a closed chart type with either an
// analytics question (measure/dimension/window/bucket, a velocity chain, a
// burnup cycle, a project or initiative trend) or a saved-view reference.
// Nothing here can be a freeform query, an expression, or a stored result --
// every answer is derived at render time from retained canonical history at
// one shared evidence frontier, so two readers holding the same revision and
// the same corpus render the same dashboard.
const SchemaDashboardV1 = "manifest.dashboard.v1"

// Frozen dashboard bounds. Every one is a fail-closed ceiling: an oversized
// dashboard is refused at validation, never truncated, because a truncated
// widget list is a different dashboard with the same name.
const (
	// MaxDashboardIdentifierBytes reuses the team-policy identifier rule so the
	// dashboard vocabulary agrees with every adjacent entity family about what
	// a canonical identifier is.
	MaxDashboardIdentifierBytes = MaxTeamPolicyIdentifierBytes
	// MaxDashboardNameBytes bounds the display label.
	MaxDashboardNameBytes = 128
	// MaxDashboardDescriptionBytes bounds the long-form explanation.
	MaxDashboardDescriptionBytes = 4 << 10
	// MaxDashboardWidgets bounds one dashboard. A render derives every widget
	// at one shared frontier in one transaction, so the widget count is also a
	// bound on how much one render may cost.
	MaxDashboardWidgets = 24
	// MaxDashboardPayloadBytes bounds the whole canonical typed payload,
	// deliberately under MaxEntityDataBytes so a valid dashboard always fits
	// the generic entity envelope carrying it.
	MaxDashboardPayloadBytes = 64 << 10
)

// DashboardRevisionAction is the closed vocabulary of what a revision does.
// There is deliberately no separate share action: one create opens a lineage
// in any scope, and the indexer authorizer applies the scope's own rule --
// authorship for a personal dashboard, an administrative grant for a shared
// one -- exactly as the saved-view authorizer forks on scope.
type DashboardRevisionAction string

const (
	DashboardActionCreate DashboardRevisionAction = "create"
	DashboardActionUpdate DashboardRevisionAction = "update"
	// DashboardActionDelete is the terminal signed tombstone. Nothing is
	// erased: the revision history stays readable, and the identity is spent.
	DashboardActionDelete DashboardRevisionAction = "delete"
)

func (a DashboardRevisionAction) Valid() bool {
	switch a {
	case DashboardActionCreate, DashboardActionUpdate, DashboardActionDelete:
		return true
	default:
		return false
	}
}

// Root reports whether this action opens a lineage.
func (a DashboardRevisionAction) Root() bool { return a == DashboardActionCreate }

// Terminal reports whether this action ends a lineage.
func (a DashboardRevisionAction) Terminal() bool { return a == DashboardActionDelete }

// DashboardRevisionActions returns the complete sorted vocabulary.
func DashboardRevisionActions() []DashboardRevisionAction {
	return []DashboardRevisionAction{DashboardActionCreate, DashboardActionDelete, DashboardActionUpdate}
}

// DashboardChartType is the closed chart vocabulary. It is presentation with a
// contract: which chart may carry which question is a frozen matrix, because a
// chart implying continuity over discrete signed readings would let rendering
// invent facts.
type DashboardChartType string

const (
	DashboardChartNumber DashboardChartType = "number"
	DashboardChartLine   DashboardChartType = "line"
	DashboardChartBar    DashboardChartType = "bar"
	DashboardChartTable  DashboardChartType = "table"
)

func (c DashboardChartType) Valid() bool {
	switch c {
	case DashboardChartNumber, DashboardChartLine, DashboardChartBar, DashboardChartTable:
		return true
	default:
		return false
	}
}

// DashboardChartTypes returns the complete sorted vocabulary.
func DashboardChartTypes() []DashboardChartType {
	return []DashboardChartType{DashboardChartBar, DashboardChartLine, DashboardChartNumber, DashboardChartTable}
}

// DashboardQuestionKind is the closed vocabulary of what a widget asks. Every
// kind names a derivation the analytics workstream already proves — there is
// no freeform kind and no escape hatch.
type DashboardQuestionKind string

const (
	// DashboardQuestionSeries is a measure/dimension/window/bucket analytics
	// series (manifest.analytics-series.v1).
	DashboardQuestionSeries DashboardQuestionKind = "series"
	// DashboardQuestionVelocityChain walks a cycle sequence chain
	// (manifest.analytics-velocity-trend.v1).
	DashboardQuestionVelocityChain DashboardQuestionKind = "velocity-chain"
	// DashboardQuestionBurnupCycle derives one cycle's burnup
	// (manifest.analytics-burnup.v1).
	DashboardQuestionBurnupCycle DashboardQuestionKind = "burnup-cycle"
	// DashboardQuestionProjectTrend and DashboardQuestionInitiativeTrend
	// derive manifest.analytics-project-trend.v1 for the named root.
	DashboardQuestionProjectTrend    DashboardQuestionKind = "project-trend"
	DashboardQuestionInitiativeTrend DashboardQuestionKind = "initiative-trend"
	// DashboardQuestionSavedView evaluates a saved view and reports its count
	// or its rows.
	DashboardQuestionSavedView DashboardQuestionKind = "saved-view"
)

func (k DashboardQuestionKind) Valid() bool {
	_, ok := dashboardChartMatrix[k]
	return ok
}

// DashboardQuestionKinds returns the complete sorted vocabulary.
func DashboardQuestionKinds() []DashboardQuestionKind {
	out := make([]DashboardQuestionKind, 0, len(dashboardChartMatrix))
	for kind := range dashboardChartMatrix {
		out = append(out, kind)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// DashboardViewMode is the closed saved-view widget vocabulary: the matched
// count, or the matched rows.
type DashboardViewMode string

const (
	DashboardViewCount DashboardViewMode = "count"
	DashboardViewList  DashboardViewMode = "list"
)

func (m DashboardViewMode) Valid() bool {
	return m == DashboardViewCount || m == DashboardViewList
}

// The frozen v1 series vocabularies, restated.
//
// These restate internal/analytics' closed measure, dimension, and bucket
// vocabularies because the protocol layer cannot import the analytics layer; a
// rule test in internal/analytics proves the two lists never drift apart --
// the same arrangement the saved-view graph relations have with
// internal/dependency. Extending any of them is a new schema name there and a
// new schema name here, never a new value.
var (
	dashboardSeriesMeasures = []string{
		"cycle_time", "lead_time", "points", "scope_change", "throughput", "wip",
	}
	dashboardSeriesDimensions = []string{
		"assignee", "customer_tier", "cycle", "project", "state_category", "team",
	}
	dashboardSeriesBuckets = []string{"day", "week", "window"}
)

// DashboardSeriesMeasures returns the restated frozen measure vocabulary.
func DashboardSeriesMeasures() []string { return append([]string(nil), dashboardSeriesMeasures...) }

// DashboardSeriesDimensions returns the restated frozen dimension vocabulary.
func DashboardSeriesDimensions() []string {
	return append([]string(nil), dashboardSeriesDimensions...)
}

// DashboardSeriesBuckets returns the restated frozen bucket vocabulary.
func DashboardSeriesBuckets() []string { return append([]string(nil), dashboardSeriesBuckets...) }

func inSortedVocabulary(vocabulary []string, value string) bool {
	for _, candidate := range vocabulary {
		if candidate == value {
			return true
		}
	}
	return false
}

// dashboardChartMatrix is the frozen question/chart compatibility matrix. A
// pair absent from this table is refused; there is no default chart, because
// guessing one would give the same signed bytes two renderings.
var dashboardChartMatrix = map[DashboardQuestionKind][]DashboardChartType{
	DashboardQuestionSeries:          {DashboardChartNumber, DashboardChartLine, DashboardChartBar, DashboardChartTable},
	DashboardQuestionVelocityChain:   {DashboardChartLine, DashboardChartBar, DashboardChartTable},
	DashboardQuestionBurnupCycle:     {DashboardChartLine, DashboardChartTable},
	DashboardQuestionProjectTrend:    {DashboardChartNumber, DashboardChartLine, DashboardChartTable},
	DashboardQuestionInitiativeTrend: {DashboardChartNumber, DashboardChartLine, DashboardChartTable},
	DashboardQuestionSavedView:       {DashboardChartNumber, DashboardChartTable},
}

// DashboardChartsForQuestion returns the sorted charts one question admits.
func DashboardChartsForQuestion(kind DashboardQuestionKind) []DashboardChartType {
	charts := append([]DashboardChartType(nil), dashboardChartMatrix[kind]...)
	sort.Slice(charts, func(i, j int) bool { return charts[i] < charts[j] })
	return charts
}

// DashboardWindowV1 is an optional explicit question window: absolute signed
// instants, both set or neither. There are deliberately no relative windows in
// v1 -- "the last 30 days" depends on the render instant, and a question whose
// meaning drifts with the wall clock is a different feature with different
// honesty obligations. A widget with no window is asked at render time with an
// explicit override.
type DashboardWindowV1 struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// DashboardQuestionV1 is one widget's stored question. Its shape is selected
// by Kind; every field not required by that kind MUST be absent, so one
// question has exactly one encoding.
type DashboardQuestionV1 struct {
	Kind DashboardQuestionKind `json:"kind"`
	// Measure and Dimension carry a series question, validated against the
	// restated frozen vocabularies.
	Measure   string `json:"measure,omitempty"`
	Dimension string `json:"dimension,omitempty"`
	// Bucket is optional for series, burnup-cycle, and the trend kinds.
	Bucket string             `json:"bucket,omitempty"`
	Window *DashboardWindowV1 `json:"window,omitempty"`
	// Cycle names the chain entry or burnup subject for the cycle kinds.
	Cycle string `json:"cycle,omitempty"`
	// Project names the exact project-family coordinate for the trend kinds. A
	// coordinate rather than an id, so the question survives renames and never
	// depends on a resolver.
	Project string `json:"project,omitempty"`
	// View and Mode carry a saved-view reference.
	View string            `json:"view,omitempty"`
	Mode DashboardViewMode `json:"mode,omitempty"`
}

// DashboardWidgetV1 is one ordered widget: a stable id, a display title, a
// chart, and a question.
type DashboardWidgetV1 struct {
	// ID is a canonical identifier unique within the dashboard. It is what a
	// render names when it declares one widget's coverage.
	ID       string                `json:"id"`
	Title    string                `json:"title"`
	Chart    DashboardChartType    `json:"chart"`
	Question DashboardQuestionV1   `json:"question"`
}

// DashboardV1 is the closed typed payload of a kind-30910 dashboard entity.
// Identity, scope, visibility, policy pinning, and lineage follow the
// saved-view precedent exactly: per-dashboard replaceable lineage under a
// namespaced `d` value, never a repository singleton.
type DashboardV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Scope, ScopeToken, and ID are the signed identity, agreeing with the
	// entity's generic scope and id, the `d` value, and DashboardCoordinate.
	Scope      ViewScope `json:"scope"`
	ScopeToken string    `json:"scope_token"`
	ID         string    `json:"id"`
	// DashboardCoordinate is the stable identity a reader names. Its author
	// component is the root principal, which need not sign every revision.
	DashboardCoordinate string                  `json:"dashboard_coordinate"`
	Action              DashboardRevisionAction `json:"action"`
	// Owner restates the coordinate's author so a reader holding only the
	// payload cannot guess wrong. It confers nothing on its own.
	Owner      string         `json:"owner"`
	Team       string         `json:"team,omitempty"`
	Visibility ViewVisibility `json:"visibility"`

	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	Name        string `json:"name"`
	Description string `json:"description,omitempty"`

	// Widgets is the ordered widget list. Order is signed: a dashboard is a
	// composition, and reordering it is an edit.
	Widgets []DashboardWidgetV1 `json:"widgets,omitempty"`
}

// Deleted reports whether this revision is the terminal tombstone.
func (d DashboardV1) Deleted() bool { return d.Action == DashboardActionDelete }

// DashboardEntityID composes the generic entity id from the scope and the
// stable dashboard id, exactly as the saved-view family does: the scope prefix
// keeps a personal and a repository dashboard of one name two identities.
func DashboardEntityID(scope ViewScope, id string) (string, error) {
	if !scope.Valid() {
		return "", fmt.Errorf("dashboard scope must be personal, team, or repository")
	}
	if !savedViewIdentifier(id) {
		return "", fmt.Errorf("dashboard id must be a canonical lowercase identifier no longer than %d bytes", MaxDashboardIdentifierBytes)
	}
	return string(scope) + "." + id, nil
}

// ParseDashboardEntityID decomposes a generic entity id into scope and id.
func ParseDashboardEntityID(entityID string) (ViewScope, string, error) {
	prefix, id, found := strings.Cut(entityID, ".")
	if !found {
		return "", "", fmt.Errorf("dashboard entity id must be <scope>.<id>")
	}
	scope := ViewScope(prefix)
	composed, err := DashboardEntityID(scope, id)
	if err != nil {
		return "", "", err
	}
	if composed != entityID {
		return "", "", fmt.Errorf("dashboard entity id is not canonically composed")
	}
	return scope, id, nil
}

// DashboardScopeToken returns the canonical scope token, reusing the
// saved-view rule: the repository for personal and repository dashboards, the
// team coordinate for team dashboards.
func DashboardScopeToken(scope ViewScope, repository, team string) (string, error) {
	return SavedViewScopeToken(scope, repository, team)
}

// DashboardScopeAnchor decomposes a scope/token pair, reusing the saved-view
// rule.
func DashboardScopeAnchor(scope ViewScope, scopeToken string) (repository, team string, err error) {
	return SavedViewScopeAnchor(scope, scopeToken)
}

// DashboardDValue builds dashboard:<encoded-scope-token>:<scope>.<id>.
func DashboardDValue(scope ViewScope, scopeToken, id string) (string, error) {
	if _, _, err := DashboardScopeAnchor(scope, scopeToken); err != nil {
		return "", err
	}
	entityID, err := DashboardEntityID(scope, id)
	if err != nil {
		return "", err
	}
	return EntityDValue(EntityDashboard, scopeToken, entityID)
}

// DashboardCoordinate builds the addressable kind-30910 coordinate of one
// owner's dashboard.
func DashboardCoordinate(owner string, scope ViewScope, scopeToken, id string) (string, error) {
	entityID, err := DashboardEntityID(scope, id)
	if err != nil {
		return "", err
	}
	if _, _, err := DashboardScopeAnchor(scope, scopeToken); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityDashboard, owner, scopeToken, entityID)
}

// ParseDashboardCoordinate decomposes a dashboard coordinate into everything a
// reader needs before it has the payload.
func ParseDashboardCoordinate(coordinate string) (owner string, scope ViewScope, scopeToken, repository, team, id string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	_, scopeToken, entityID, err := parseEntityCoordinate(coordinate, EntityDashboard)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	scope, id, err = ParseDashboardEntityID(entityID)
	if err != nil {
		return "", "", "", "", "", "", fmt.Errorf("dashboard coordinate id: %w", err)
	}
	repository, team, err = DashboardScopeAnchor(scope, scopeToken)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	owner = parts[1]
	if len(owner) != 64 || !isHex(owner, 32) || owner != strings.ToLower(owner) {
		return "", "", "", "", "", "", fmt.Errorf("dashboard coordinate owner must be a lowercase public key")
	}
	return owner, scope, scopeToken, repository, team, id, nil
}

// DashboardAnchor returns the coordinate a dashboard event MUST carry in its
// single `a` tag: the scope token, in every scope.
func DashboardAnchor(payload DashboardV1) (string, error) {
	return DashboardScopeToken(payload.Scope, payload.Repository, payload.Team)
}

// canonicalDashboardQuestion validates one widget's question against its
// kind's exact shape. The refusals name the closed vocabularies in the
// coordinator's words, because these strings are what a caller is told.
func canonicalDashboardQuestion(widget DashboardWidgetV1, repository string) error {
	question := widget.Question
	if !question.Kind.Valid() {
		return fmt.Errorf("widget %q question kind %q is not one of series, velocity-chain, burnup-cycle, project-trend, initiative-trend, or saved-view; the vocabulary is closed and an extension is a new schema name",
			widget.ID, question.Kind)
	}
	charts := dashboardChartMatrix[question.Kind]
	allowed := false
	for _, chart := range charts {
		if chart == widget.Chart {
			allowed = true
		}
	}
	if !allowed {
		return fmt.Errorf("widget %q chart %q cannot carry a %s question; it admits %v",
			widget.ID, widget.Chart, question.Kind, DashboardChartsForQuestion(question.Kind))
	}

	forbid := func(name, value string) error {
		if value != "" {
			return fmt.Errorf("widget %q %s question forbids %s", widget.ID, question.Kind, name)
		}
		return nil
	}
	if question.Window != nil {
		if question.Kind == DashboardQuestionVelocityChain || question.Kind == DashboardQuestionBurnupCycle || question.Kind == DashboardQuestionSavedView {
			return fmt.Errorf("widget %q %s question forbids a window; its subject carries its own signed boundaries", widget.ID, question.Kind)
		}
		if question.Window.From <= 0 || question.Window.To <= question.Window.From {
			return fmt.Errorf("widget %q window must be positive signed instants with to after from", widget.ID)
		}
	}
	if question.Bucket != "" {
		if question.Kind == DashboardQuestionVelocityChain || question.Kind == DashboardQuestionSavedView {
			return fmt.Errorf("widget %q %s question forbids a bucket", widget.ID, question.Kind)
		}
		if !inSortedVocabulary(dashboardSeriesBuckets, question.Bucket) {
			return fmt.Errorf("widget %q bucket %q is not one of %v; the vocabulary is closed", widget.ID, question.Bucket, dashboardSeriesBuckets)
		}
	}

	switch question.Kind {
	case DashboardQuestionSeries:
		if !inSortedVocabulary(dashboardSeriesMeasures, question.Measure) {
			return fmt.Errorf("widget %q measure %q is not one of %v; the vocabulary is closed and an extension is a new schema name",
				widget.ID, question.Measure, dashboardSeriesMeasures)
		}
		if !inSortedVocabulary(dashboardSeriesDimensions, question.Dimension) {
			return fmt.Errorf("widget %q dimension %q is not one of %v; the vocabulary is closed and an extension is a new schema name",
				widget.ID, question.Dimension, dashboardSeriesDimensions)
		}
		for name, value := range map[string]string{"cycle": question.Cycle, "project": question.Project, "view": question.View, "mode": string(question.Mode)} {
			if err := forbid(name, value); err != nil {
				return err
			}
		}
	case DashboardQuestionVelocityChain, DashboardQuestionBurnupCycle:
		if _, _, _, _, err := ParseCycleCoordinate(question.Cycle); err != nil {
			return fmt.Errorf("widget %q %s question requires a cycle coordinate: %v", widget.ID, question.Kind, err)
		}
		if repo, err := func() (string, error) { _, r, _, _, e := ParseCycleCoordinate(question.Cycle); return r, e }(); err == nil && repo != repository {
			return fmt.Errorf("widget %q cycle is not anchored in repository %s", widget.ID, repository)
		}
		for name, value := range map[string]string{"measure": question.Measure, "dimension": question.Dimension, "project": question.Project, "view": question.View, "mode": string(question.Mode)} {
			if err := forbid(name, value); err != nil {
				return err
			}
		}
	case DashboardQuestionProjectTrend, DashboardQuestionInitiativeTrend:
		_, _, repo, _, err := ParseProjectCoordinate(question.Project)
		if err != nil {
			return fmt.Errorf("widget %q %s question requires a project-family coordinate: %v", widget.ID, question.Kind, err)
		}
		if repo != repository {
			return fmt.Errorf("widget %q project is not anchored in repository %s", widget.ID, repository)
		}
		for name, value := range map[string]string{"measure": question.Measure, "dimension": question.Dimension, "cycle": question.Cycle, "view": question.View, "mode": string(question.Mode)} {
			if err := forbid(name, value); err != nil {
				return err
			}
		}
	case DashboardQuestionSavedView:
		if _, _, _, repo, _, _, err := ParseSavedViewCoordinate(question.View); err != nil {
			return fmt.Errorf("widget %q saved-view question requires a saved-view coordinate: %v", widget.ID, err)
		} else if repo != repository {
			return fmt.Errorf("widget %q saved view is not anchored in repository %s", widget.ID, repository)
		}
		if !question.Mode.Valid() {
			return fmt.Errorf("widget %q saved-view mode %q is not count or list; the vocabulary is closed", widget.ID, question.Mode)
		}
		// The chart/mode agreement is stricter than the matrix: a count is one
		// number and a list is rows, and a chart implying otherwise would
		// render a shape the answer does not have.
		if question.Mode == DashboardViewCount && widget.Chart != DashboardChartNumber {
			return fmt.Errorf("widget %q saved-view count renders as a number", widget.ID)
		}
		if question.Mode == DashboardViewList && widget.Chart != DashboardChartTable {
			return fmt.Errorf("widget %q saved-view list renders as a table", widget.ID)
		}
		for name, value := range map[string]string{"measure": question.Measure, "dimension": question.Dimension, "cycle": question.Cycle, "project": question.Project} {
			if err := forbid(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

// CanonicalDashboardV1 validates a dashboard payload and returns its canonical
// form.
func CanonicalDashboardV1(input DashboardV1) (DashboardV1, error) {
	payload := input
	if payload.Schema != SchemaDashboardV1 {
		return DashboardV1{}, fmt.Errorf("dashboard schema must be %s", SchemaDashboardV1)
	}
	if !payload.Action.Valid() {
		return DashboardV1{}, fmt.Errorf("action must be one of create, update, or delete")
	}
	if !payload.Scope.Valid() {
		return DashboardV1{}, fmt.Errorf("scope must be personal, team, or repository")
	}
	scopeToken, err := DashboardScopeToken(payload.Scope, payload.Repository, payload.Team)
	if err != nil {
		return DashboardV1{}, err
	}
	if payload.ScopeToken != scopeToken {
		return DashboardV1{}, fmt.Errorf("scope_token does not match the dashboard repository and team")
	}
	if !savedViewIdentifier(payload.ID) {
		return DashboardV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxDashboardIdentifierBytes)
	}
	visibility, _ := payload.Scope.Visibility()
	if payload.Visibility != visibility {
		return DashboardV1{}, fmt.Errorf("visibility of a %s dashboard must be %s", payload.Scope, visibility)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return DashboardV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return DashboardV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Owner) {
		return DashboardV1{}, fmt.Errorf("owner must be a lowercase public key")
	}

	owner, coordinateScope, coordinateToken, _, _, coordinateID, err := ParseDashboardCoordinate(payload.DashboardCoordinate)
	if err != nil {
		return DashboardV1{}, fmt.Errorf("dashboard_coordinate: %w", err)
	}
	if coordinateScope != payload.Scope || coordinateToken != payload.ScopeToken || coordinateID != payload.ID {
		return DashboardV1{}, fmt.Errorf("dashboard_coordinate does not match the dashboard scope and id")
	}
	if owner != payload.Owner {
		return DashboardV1{}, fmt.Errorf("owner must be the dashboard_coordinate author")
	}

	if payload.Action.Root() && payload.PreviousEventID != "" {
		return DashboardV1{}, fmt.Errorf("a create revision opens a lineage and names no predecessor")
	}
	if !payload.Action.Root() {
		if payload.PreviousEventID == "" {
			return DashboardV1{}, fmt.Errorf("a %s revision must name the revision it replaces", payload.Action)
		}
		if !lowerHexID(payload.PreviousEventID) {
			return DashboardV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
		}
	}
	if !savedViewDisplayName(payload.Name) {
		return DashboardV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxDashboardNameBytes)
	}
	if payload.Description != "" && !savedViewDescription(payload.Description) {
		return DashboardV1{}, fmt.Errorf("description must be canonical UTF-8 no longer than %d bytes", MaxDashboardDescriptionBytes)
	}

	if payload.Deleted() {
		// A tombstone states that the identity is spent; it asks nothing, so
		// it carries no widgets.
		if len(payload.Widgets) != 0 {
			return DashboardV1{}, fmt.Errorf("a delete revision must not carry widgets")
		}
		if payload.Description != "" {
			return DashboardV1{}, fmt.Errorf("a delete revision must not carry a description")
		}
	} else {
		if len(payload.Widgets) == 0 {
			return DashboardV1{}, fmt.Errorf("a dashboard carries at least one widget")
		}
		if len(payload.Widgets) > MaxDashboardWidgets {
			return DashboardV1{}, fmt.Errorf("a dashboard carries at most %d widgets", MaxDashboardWidgets)
		}
		seen := map[string]struct{}{}
		for _, widget := range payload.Widgets {
			if !savedViewIdentifier(widget.ID) {
				return DashboardV1{}, fmt.Errorf("widget id %q must be a canonical lowercase identifier", widget.ID)
			}
			if _, duplicate := seen[widget.ID]; duplicate {
				return DashboardV1{}, fmt.Errorf("widget id %q is repeated; widget ids are unique within a dashboard", widget.ID)
			}
			seen[widget.ID] = struct{}{}
			if !savedViewDisplayName(widget.Title) {
				return DashboardV1{}, fmt.Errorf("widget %q title must be canonical non-empty UTF-8 no longer than %d bytes", widget.ID, MaxDashboardNameBytes)
			}
			if !widget.Chart.Valid() {
				return DashboardV1{}, fmt.Errorf("widget %q chart %q is not one of number, line, bar, or table; the vocabulary is closed and an extension is a new schema name", widget.ID, widget.Chart)
			}
			if err := canonicalDashboardQuestion(widget, payload.Repository); err != nil {
				return DashboardV1{}, err
			}
		}
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return DashboardV1{}, fmt.Errorf("encode dashboard: %w", err)
	}
	if len(encoded) > MaxDashboardPayloadBytes {
		return DashboardV1{}, fmt.Errorf("dashboard payload exceeds %d bytes", MaxDashboardPayloadBytes)
	}
	return payload, nil
}

// ValidateDashboard reports whether a dashboard is valid and already
// canonically encoded, so one dashboard has one encoding and one digest.
func ValidateDashboard(payload DashboardV1) error {
	canonical, err := CanonicalDashboardV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("dashboard is not canonically ordered")
	}
	return nil
}

// ValidateDashboardRevisionSuccession enforces the cross-revision invariants,
// mirroring the saved-view rule: identity, owner, and visibility are
// immutable, and deletion is terminal.
func ValidateDashboardRevisionSuccession(previous, next DashboardV1) error {
	if previous.DashboardCoordinate != next.DashboardCoordinate {
		return fmt.Errorf("dashboard revision changes its stable coordinate")
	}
	if previous.ID != next.ID || previous.Repository != next.Repository ||
		previous.Scope != next.Scope || previous.ScopeToken != next.ScopeToken || previous.Team != next.Team {
		return fmt.Errorf("dashboard revision changes its identity")
	}
	if previous.Owner != next.Owner {
		return fmt.Errorf("dashboard revision changes its owner")
	}
	if previous.Visibility != next.Visibility {
		return fmt.Errorf("dashboard revision changes its visibility")
	}
	if next.Action.Root() {
		return fmt.Errorf("dashboard revision %q opens a new lineage and cannot replace a revision", next.Action)
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("dashboard revision must name the revision it replaces")
	}
	if previous.Deleted() {
		return fmt.Errorf("dashboard is deleted and accepts no further revisions")
	}
	return nil
}

// BuildDashboardEntity constructs the kind-30910 dashboard entity: generic
// scope is the scope token, generic id is <scope>.<id>, `d` is
// dashboard:<encoded-scope-token>:<scope>.<id>, and the single `a` tag is the
// scope token.
func BuildDashboardEntity(payload DashboardV1) (CollaborationEntity, error) {
	canonical, err := CanonicalDashboardV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	entityID, err := DashboardEntityID(canonical.Scope, canonical.ID)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityDashboard, canonical.ScopeToken, entityID, canonical)
}

// DecodeDashboard strictly decodes a dashboard entity and proves its generic
// identity agrees with its typed payload.
func DecodeDashboard(entity CollaborationEntity) (DashboardV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return DashboardV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityDashboard {
		return DashboardV1{}, fmt.Errorf("entity is not a dashboard")
	}
	var payload DashboardV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return DashboardV1{}, fmt.Errorf("decode dashboard: %w", err)
	}
	if err := ValidateDashboard(payload); err != nil {
		return DashboardV1{}, err
	}
	entityID, err := DashboardEntityID(payload.Scope, payload.ID)
	if err != nil {
		return DashboardV1{}, err
	}
	if entity.Scope != payload.ScopeToken || entity.ID != entityID {
		return DashboardV1{}, fmt.Errorf("dashboard entity identity does not match data")
	}
	return payload, nil
}
