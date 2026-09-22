package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	// Embedded tzdata makes canonical time-zone validation a property of the
	// protocol rather than of the host, for the same reason a cycle needs it:
	// the same signed view must resolve the same relative dates for a reader
	// whose machine carries no zone database.
	_ "time/tzdata"
	"unicode/utf8"

	// internal/search is a leaf package: it imports nothing from this module.
	// A saved view stores normalized full-text terms rather than a query
	// string, and "normalized" has to mean exactly one thing, so the protocol
	// reuses the landed tokenizer instead of growing a second one that could
	// disagree with the index about what a term is.
	"github.com/chebizarro/nostrig/internal/search"
)

// A saved view is a signed, declarative question about tasks: a bounded Boolean
// filter over materialized task state, an ordering, an optional grouping, and a
// display configuration. It is the authoritative artifact -- a relay-direct
// client evaluates it with no server, no SQL, and no API -- so the payload can
// never contain executable code, a query language, a backend expression, or a
// credential. Everything a reader needs to reproduce a result is either in the
// signed payload or in the task state the payload names.
//
// Membership is never stored in a view. A view is a predicate; the answer is
// derived from task state at an explicit evaluation instant against an explicit
// fact snapshot, so two readers holding the same revision and the same facts get
// the same answer without anyone publishing a result.
const SchemaSavedViewV1 = "manifest.saved-view.v1"

// Frozen saved-view bounds. Every one of these is a fail-closed ceiling: an
// oversized view is refused at validation, never truncated, because a truncated
// filter is a different question with the same name.
const (
	// MaxSavedViewIdentifierBytes reuses the team-policy identifier rule so the
	// view vocabulary agrees with every adjacent entity family about what a
	// canonical identifier is.
	MaxSavedViewIdentifierBytes = MaxTeamPolicyIdentifierBytes
	// MaxSavedViewNameBytes bounds the display label a column repeats.
	MaxSavedViewNameBytes = 128
	// MaxSavedViewDescriptionBytes bounds the long-form explanation.
	MaxSavedViewDescriptionBytes = 4 << 10
	// MaxSavedViewPayloadBytes bounds the whole canonical typed payload. It is
	// deliberately under MaxEntityDataBytes so a valid view always fits the
	// generic entity envelope that carries it.
	MaxSavedViewPayloadBytes = 96 << 10
	// MaxSavedViewFilterBytes, MaxSavedViewFilterNodes, and
	// MaxSavedViewFilterDepth bound the AST three independent ways: bytes bound
	// what a relay stores, nodes bound what an evaluator walks, and depth bounds
	// the recursion a client-side port has to survive.
	MaxSavedViewFilterBytes = 64 << 10
	MaxSavedViewFilterNodes = 256
	MaxSavedViewFilterDepth = 16
	// MinSavedViewBranchChildren and MaxSavedViewBranchChildren bound an AND/OR
	// node. A one-child conjunction is the child itself written twice, so it is
	// refused rather than silently folded.
	MinSavedViewBranchChildren = 2
	MaxSavedViewBranchChildren = 32
	// MaxSavedViewPredicateValues bounds one predicate's value set.
	MaxSavedViewPredicateValues = 64
	// MaxSavedViewTerms and MaxSavedViewTermRunes bound a full-text predicate.
	MaxSavedViewTerms     = 32
	MaxSavedViewTermRunes = 64
	// MaxSavedViewMatchValueBytes bounds one scalar match value.
	MaxSavedViewMatchValueBytes = 128
	// MaxSavedViewSortKeys bounds the explicit sort. The mandatory task_id
	// tie-breaker is appended by the evaluator and is not one of these keys.
	MaxSavedViewSortKeys = 3
	// MaxSavedViewColumns bounds a display configuration.
	MaxSavedViewColumns = 16
	// MinSavedViewGraphDepth and MaxSavedViewGraphDepth bound graph traversal.
	// Depth 1 is a direct edge.
	MinSavedViewGraphDepth = 1
	MaxSavedViewGraphDepth = 16
	// MaxSavedViewRelativeDays bounds a relative date bound to ten years either
	// side of the evaluation instant.
	MaxSavedViewRelativeDays = 3650
)

// ViewScope is the closed vocabulary of who a view belongs to. It is part of
// the signed identity -- it is encoded into the entity id, so it is inside the
// `d` value and inside the coordinate -- because scope selects the authorization
// rule, and a scope a reader had to infer from a mutable payload field would let
// personal authorship masquerade as shared administration.
type ViewScope string

const (
	// ViewScopePersonal is one principal's own view. It is anchored at the
	// repository so a relay-direct client discovers it in the repository round
	// it already runs; the owner is the coordinate's author, not a payload
	// claim, so anchoring never implies the repository owns it.
	ViewScopePersonal ViewScope = "personal"
	// ViewScopeTeam is a view shared with one team and anchored at that team.
	ViewScopeTeam ViewScope = "team"
	// ViewScopeRepository is a view shared with a whole repository.
	ViewScopeRepository ViewScope = "repository"
)

var viewScopes = map[ViewScope]struct{}{
	ViewScopePersonal: {}, ViewScopeTeam: {}, ViewScopeRepository: {},
}

func (s ViewScope) Valid() bool {
	_, ok := viewScopes[s]
	return ok
}

// ViewScopes returns the complete sorted vocabulary so consumers and
// documentation can be checked against it rather than a hand-kept copy.
func ViewScopes() []ViewScope {
	out := make([]ViewScope, 0, len(viewScopes))
	for scope := range viewScopes {
		out = append(out, scope)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Visibility returns the one visibility a scope has.
func (s ViewScope) Visibility() (ViewVisibility, bool) {
	switch s {
	case ViewScopePersonal:
		return ViewVisibilityPersonal, true
	case ViewScopeTeam:
		return ViewVisibilityTeam, true
	case ViewScopeRepository:
		return ViewVisibilityRepository, true
	default:
		return "", false
	}
}

// ViewVisibility is who may read a view. It is an authorization boundary and
// never encryption: a personal view is plaintext on the relay, and its privacy
// claim is exactly "services and clients that honour this contract will not show
// it to anyone else".
type ViewVisibility string

const (
	ViewVisibilityPersonal   ViewVisibility = "personal"
	ViewVisibilityTeam       ViewVisibility = "team"
	ViewVisibilityRepository ViewVisibility = "repository"
)

func (v ViewVisibility) Valid() bool {
	switch v {
	case ViewVisibilityPersonal, ViewVisibilityTeam, ViewVisibilityRepository:
		return true
	default:
		return false
	}
}

// SavedViewRevisionAction is the closed vocabulary of what a view revision does.
// It is signed rather than inferred because it selects the exact registry method
// a grant must scope to: an author holding authority to keep a personal view
// must not be able to publish a repository-wide one with it.
type SavedViewRevisionAction string

const (
	// SavedViewActionCreate opens a personal lineage.
	SavedViewActionCreate SavedViewRevisionAction = "create"
	// SavedViewActionShare opens a team or repository lineage. The shared entity
	// carries its complete AST: it may pin the revision it was copied from, but
	// it never depends on that revision to be usable relay-direct.
	SavedViewActionShare SavedViewRevisionAction = "share"
	// SavedViewActionUpdate revises a live view.
	SavedViewActionUpdate SavedViewRevisionAction = "update"
	// SavedViewActionDelete is the terminal signed tombstone. Nothing is erased:
	// the revision history stays readable, and the identity is spent forever.
	SavedViewActionDelete SavedViewRevisionAction = "delete"
)

var savedViewRevisionActions = map[SavedViewRevisionAction]struct{}{
	SavedViewActionCreate: {}, SavedViewActionShare: {},
	SavedViewActionUpdate: {}, SavedViewActionDelete: {},
}

func (a SavedViewRevisionAction) Valid() bool {
	_, ok := savedViewRevisionActions[a]
	return ok
}

// Root reports whether this action opens a lineage rather than succeeding one.
func (a SavedViewRevisionAction) Root() bool {
	return a == SavedViewActionCreate || a == SavedViewActionShare
}

// Terminal reports whether this action ends a lineage.
func (a SavedViewRevisionAction) Terminal() bool { return a == SavedViewActionDelete }

// SavedViewRevisionActions returns the complete sorted vocabulary.
func SavedViewRevisionActions() []SavedViewRevisionAction {
	out := make([]SavedViewRevisionAction, 0, len(savedViewRevisionActions))
	for action := range savedViewRevisionActions {
		out = append(out, action)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ViewNodeKind is the closed tagged-union tag of a filter node.
type ViewNodeKind string

const (
	ViewNodeAnd       ViewNodeKind = "and"
	ViewNodeOr        ViewNodeKind = "or"
	ViewNodeNot       ViewNodeKind = "not"
	ViewNodePredicate ViewNodeKind = "predicate"
)

func (k ViewNodeKind) Valid() bool {
	switch k {
	case ViewNodeAnd, ViewNodeOr, ViewNodeNot, ViewNodePredicate:
		return true
	default:
		return false
	}
}

// ViewNodeKinds returns the complete sorted vocabulary.
func ViewNodeKinds() []ViewNodeKind {
	return []ViewNodeKind{ViewNodeAnd, ViewNodeNot, ViewNodeOr, ViewNodePredicate}
}

// ViewPredicateField is the closed vocabulary of what a predicate asks about.
// Every field names either a TaskStateV3 field or one explicitly supplied
// projection fact; nothing here can be a computed expression.
type ViewPredicateField string

const (
	ViewFieldStatus         ViewPredicateField = "status"
	ViewFieldStatusCategory ViewPredicateField = "status-category"
	ViewFieldAssignee       ViewPredicateField = "assignee"
	ViewFieldPriority       ViewPredicateField = "priority"
	ViewFieldIssueType      ViewPredicateField = "issue-type"
	ViewFieldLabels         ViewPredicateField = "labels"
	ViewFieldCreatedAt      ViewPredicateField = "created-at"
	ViewFieldUpdatedAt      ViewPredicateField = "updated-at"
	ViewFieldDueAt          ViewPredicateField = "due-at"
	ViewFieldProject        ViewPredicateField = "project"
	ViewFieldCycle          ViewPredicateField = "cycle"
	ViewFieldTeam           ViewPredicateField = "team"
	ViewFieldFullText       ViewPredicateField = "full-text"
	ViewFieldDependencyTo   ViewPredicateField = "dependency-to"
	ViewFieldDependencyFrom ViewPredicateField = "dependency-from"
	ViewFieldDescendantOf   ViewPredicateField = "descendant-of"
	ViewFieldAncestorOf     ViewPredicateField = "ancestor-of"
)

// ViewPredicateOperator is the closed operator vocabulary.
type ViewPredicateOperator string

const (
	// ViewOperatorIn is set membership over a scalar field.
	ViewOperatorIn ViewPredicateOperator = "in"
	// ViewOperatorIsMissing is true only for an absent scalar, a nil timestamp,
	// or an empty collection. It is not the negation of `in`: NOT(in) is also
	// true for a present value that is not listed.
	ViewOperatorIsMissing ViewPredicateOperator = "is-missing"
	// ViewOperatorContainsAll and ViewOperatorContainsAny are collection
	// predicates. Their value list is never empty, so both are false on an
	// empty collection rather than vacuously true.
	ViewOperatorContainsAll ViewPredicateOperator = "contains-all"
	ViewOperatorContainsAny ViewPredicateOperator = "contains-any"
	// ViewOperatorRange is a half-open [from,to) timestamp interval.
	ViewOperatorRange ViewPredicateOperator = "range"
	// ViewOperatorAllTerms requires every normalized term to occur.
	ViewOperatorAllTerms ViewPredicateOperator = "all-terms"
	// ViewOperatorTraverse is bounded graph reachability.
	ViewOperatorTraverse ViewPredicateOperator = "traverse"
)

func (o ViewPredicateOperator) Valid() bool {
	switch o {
	case ViewOperatorIn, ViewOperatorIsMissing, ViewOperatorContainsAll, ViewOperatorContainsAny,
		ViewOperatorRange, ViewOperatorAllTerms, ViewOperatorTraverse:
		return true
	default:
		return false
	}
}

// savedViewFieldOperators is the frozen field/operator matrix. A field/operator
// pair absent from this table is refused; there is no default operator, because
// guessing one would give the same signed bytes two meanings.
var savedViewFieldOperators = map[ViewPredicateField][]ViewPredicateOperator{
	ViewFieldStatus:         {ViewOperatorIn},
	ViewFieldStatusCategory: {ViewOperatorIn},
	ViewFieldAssignee:       {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldPriority:       {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldIssueType:      {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldLabels:         {ViewOperatorContainsAll, ViewOperatorContainsAny, ViewOperatorIsMissing},
	ViewFieldCreatedAt:      {ViewOperatorRange, ViewOperatorIsMissing},
	ViewFieldUpdatedAt:      {ViewOperatorRange, ViewOperatorIsMissing},
	ViewFieldDueAt:          {ViewOperatorRange, ViewOperatorIsMissing},
	ViewFieldProject:        {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldCycle:          {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldTeam:           {ViewOperatorIn, ViewOperatorIsMissing},
	ViewFieldFullText:       {ViewOperatorAllTerms},
	ViewFieldDependencyTo:   {ViewOperatorTraverse},
	ViewFieldDependencyFrom: {ViewOperatorTraverse},
	ViewFieldDescendantOf:   {ViewOperatorTraverse},
	ViewFieldAncestorOf:     {ViewOperatorTraverse},
}

func (f ViewPredicateField) Valid() bool {
	_, ok := savedViewFieldOperators[f]
	return ok
}

// Graph reports whether this field is answered from the dependency or hierarchy
// snapshot rather than from the task's own fields.
func (f ViewPredicateField) Graph() bool {
	switch f {
	case ViewFieldDependencyTo, ViewFieldDependencyFrom, ViewFieldDescendantOf, ViewFieldAncestorOf:
		return true
	default:
		return false
	}
}

// ViewPredicateFields returns the complete sorted vocabulary.
func ViewPredicateFields() []ViewPredicateField {
	out := make([]ViewPredicateField, 0, len(savedViewFieldOperators))
	for field := range savedViewFieldOperators {
		out = append(out, field)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ViewFieldOperators returns the sorted operators one field admits.
func ViewFieldOperators(field ViewPredicateField) []ViewPredicateOperator {
	operators := append([]ViewPredicateOperator(nil), savedViewFieldOperators[field]...)
	sort.Slice(operators, func(i, j int) bool { return operators[i] < operators[j] })
	return operators
}

// ViewGraphRelation is the closed dependency-relation vocabulary a graph
// predicate may traverse. It restates internal/dependency's frozen relation set
// because the protocol layer cannot import the graph layer; a rule test in
// internal/dependency proves the two lists never drift apart.
type ViewGraphRelation string

const (
	ViewRelationBlocks         ViewGraphRelation = "blocks"
	ViewRelationBlockedBy      ViewGraphRelation = "blocked-by"
	ViewRelationTracks         ViewGraphRelation = "tracks"
	ViewRelationRelated        ViewGraphRelation = "related"
	ViewRelationParentChild    ViewGraphRelation = "parent-child"
	ViewRelationDiscoveredFrom ViewGraphRelation = "discovered-from"
	ViewRelationUntil          ViewGraphRelation = "until"
	ViewRelationCausedBy       ViewGraphRelation = "caused-by"
	ViewRelationValidates      ViewGraphRelation = "validates"
	ViewRelationSupersedes     ViewGraphRelation = "supersedes"
)

var viewGraphRelations = []ViewGraphRelation{
	ViewRelationBlockedBy, ViewRelationBlocks, ViewRelationCausedBy, ViewRelationDiscoveredFrom,
	ViewRelationParentChild, ViewRelationRelated, ViewRelationSupersedes, ViewRelationTracks,
	ViewRelationUntil, ViewRelationValidates,
}

func (r ViewGraphRelation) Valid() bool {
	for _, candidate := range viewGraphRelations {
		if r == candidate {
			return true
		}
	}
	return false
}

// ViewGraphRelations returns the complete sorted relation vocabulary.
func ViewGraphRelations() []ViewGraphRelation {
	return append([]ViewGraphRelation(nil), viewGraphRelations...)
}

// ViewSortField is the closed sort vocabulary.
type ViewSortField string

const (
	ViewSortRelevance      ViewSortField = "relevance"
	ViewSortTitle          ViewSortField = "title"
	ViewSortStatus         ViewSortField = "status"
	ViewSortStatusCategory ViewSortField = "status-category"
	ViewSortAssignee       ViewSortField = "assignee"
	ViewSortPriority       ViewSortField = "priority"
	ViewSortCreatedAt      ViewSortField = "created-at"
	ViewSortUpdatedAt      ViewSortField = "updated-at"
	ViewSortDueAt          ViewSortField = "due-at"
	ViewSortProject        ViewSortField = "project"
	ViewSortCycle          ViewSortField = "cycle"
	ViewSortTeam           ViewSortField = "team"
	ViewSortTaskID         ViewSortField = "task-id"
)

var viewSortFields = []ViewSortField{
	ViewSortAssignee, ViewSortCreatedAt, ViewSortCycle, ViewSortDueAt, ViewSortPriority,
	ViewSortProject, ViewSortRelevance, ViewSortStatus, ViewSortStatusCategory,
	ViewSortTaskID, ViewSortTeam, ViewSortTitle, ViewSortUpdatedAt,
}

func (f ViewSortField) Valid() bool {
	for _, candidate := range viewSortFields {
		if f == candidate {
			return true
		}
	}
	return false
}

// ViewSortFields returns the complete sorted vocabulary.
func ViewSortFields() []ViewSortField {
	return append([]ViewSortField(nil), viewSortFields...)
}

// ViewSortDirection is the closed direction vocabulary.
type ViewSortDirection string

const (
	ViewSortAscending  ViewSortDirection = "asc"
	ViewSortDescending ViewSortDirection = "desc"
)

func (d ViewSortDirection) Valid() bool {
	return d == ViewSortAscending || d == ViewSortDescending
}

// ViewNullsPlacement says where a key's missing values go. It is required
// rather than defaulted: "oldest first" and "undated last" are different
// questions, and a reader must not have to guess which one was meant.
type ViewNullsPlacement string

const (
	ViewNullsFirst ViewNullsPlacement = "nulls-first"
	ViewNullsLast  ViewNullsPlacement = "nulls-last"
)

func (p ViewNullsPlacement) Valid() bool {
	return p == ViewNullsFirst || p == ViewNullsLast
}

// ViewGroupField is the closed grouping vocabulary.
type ViewGroupField string

const (
	ViewGroupStatus         ViewGroupField = "status"
	ViewGroupStatusCategory ViewGroupField = "status-category"
	ViewGroupAssignee       ViewGroupField = "assignee"
	ViewGroupPriority       ViewGroupField = "priority"
	ViewGroupIssueType      ViewGroupField = "issue-type"
	ViewGroupProject        ViewGroupField = "project"
	ViewGroupCycle          ViewGroupField = "cycle"
	ViewGroupTeam           ViewGroupField = "team"
)

var viewGroupFields = []ViewGroupField{
	ViewGroupAssignee, ViewGroupCycle, ViewGroupIssueType, ViewGroupPriority,
	ViewGroupProject, ViewGroupStatus, ViewGroupStatusCategory, ViewGroupTeam,
}

func (f ViewGroupField) Valid() bool {
	for _, candidate := range viewGroupFields {
		if f == candidate {
			return true
		}
	}
	return false
}

// ViewGroupFields returns the complete sorted vocabulary.
func ViewGroupFields() []ViewGroupField {
	return append([]ViewGroupField(nil), viewGroupFields...)
}

// ViewLayout is the closed layout vocabulary.
type ViewLayout string

const (
	ViewLayoutList  ViewLayout = "list"
	ViewLayoutTable ViewLayout = "table"
	ViewLayoutBoard ViewLayout = "board"
)

func (l ViewLayout) Valid() bool {
	switch l {
	case ViewLayoutList, ViewLayoutTable, ViewLayoutBoard:
		return true
	default:
		return false
	}
}

// ViewLayouts returns the complete sorted vocabulary.
func ViewLayouts() []ViewLayout {
	return []ViewLayout{ViewLayoutBoard, ViewLayoutList, ViewLayoutTable}
}

// ViewDensity is the closed density hint vocabulary.
type ViewDensity string

const (
	ViewDensityCompact     ViewDensity = "compact"
	ViewDensityComfortable ViewDensity = "comfortable"
)

func (d ViewDensity) Valid() bool {
	return d == ViewDensityCompact || d == ViewDensityComfortable
}

// ViewColumn is the closed display-column vocabulary.
type ViewColumn string

const (
	ViewColumnTitle     ViewColumn = "title"
	ViewColumnStatus    ViewColumn = "status"
	ViewColumnPriority  ViewColumn = "priority"
	ViewColumnAssignee  ViewColumn = "assignee"
	ViewColumnLabels    ViewColumn = "labels"
	ViewColumnProject   ViewColumn = "project"
	ViewColumnCycle     ViewColumn = "cycle"
	ViewColumnTeam      ViewColumn = "team"
	ViewColumnDueAt     ViewColumn = "due-at"
	ViewColumnUpdatedAt ViewColumn = "updated-at"
	ViewColumnCreatedAt ViewColumn = "created-at"
	ViewColumnIssueType ViewColumn = "issue-type"
)

var viewColumns = []ViewColumn{
	ViewColumnAssignee, ViewColumnCreatedAt, ViewColumnCycle, ViewColumnDueAt,
	ViewColumnIssueType, ViewColumnLabels, ViewColumnPriority, ViewColumnProject,
	ViewColumnStatus, ViewColumnTeam, ViewColumnTitle, ViewColumnUpdatedAt,
}

func (c ViewColumn) Valid() bool {
	for _, candidate := range viewColumns {
		if c == candidate {
			return true
		}
	}
	return false
}

// ViewColumns returns the complete sorted vocabulary.
func ViewColumns() []ViewColumn {
	return append([]ViewColumn(nil), viewColumns...)
}

// ViewDateBoundV1 is one end of a date interval: either an absolute instant or
// an offset in local days from the evaluation instant's local day.
//
// Exactly one form is set. A relative bound is resolved against one explicitly
// supplied evaluation instant in the view's required IANA zone, so "due this
// week" is a stable question: two readers evaluating one revision at one instant
// get one answer, and a stored result can say which instant produced it.
type ViewDateBoundV1 struct {
	At           *int64 `json:"at,omitempty"`
	RelativeDays *int32 `json:"relative_days,omitempty"`
}

// ViewPredicateV1 is one leaf question. Its shape is selected by field and
// operator; every field not required by that pair MUST be absent, so one
// predicate has exactly one encoding.
type ViewPredicateV1 struct {
	Field    ViewPredicateField    `json:"field"`
	Operator ViewPredicateOperator `json:"operator"`
	// Values is the sorted unique value set of a string-valued predicate: a
	// status, an identity, a label, a coordinate, or a graph target.
	Values []string `json:"values,omitempty"`
	// Numbers is the sorted unique value set of `priority in`.
	Numbers []int32 `json:"numbers,omitempty"`
	// Terms is the sorted unique normalized term set of a full-text predicate.
	// It is never a query string: no operators, no syntax, nothing a backend
	// could interpret.
	Terms []string `json:"terms,omitempty"`
	// From and To bound a half-open [from,to) interval. At least one is set.
	From *ViewDateBoundV1 `json:"from,omitempty"`
	To   *ViewDateBoundV1 `json:"to,omitempty"`
	// Relations is the sorted unique relation set a dependency traversal may
	// follow. It is required for dependency predicates and forbidden elsewhere.
	Relations []ViewGraphRelation `json:"relations,omitempty"`
	// Depth bounds a traversal. 1 is a direct edge or an immediate parent.
	Depth uint8 `json:"depth,omitempty"`
}

// ViewExpressionV1 is the tagged-union filter node.
type ViewExpressionV1 struct {
	Kind      ViewNodeKind       `json:"kind"`
	Children  []ViewExpressionV1 `json:"children,omitempty"`
	Predicate *ViewPredicateV1   `json:"predicate,omitempty"`
}

// ViewSortV1 is one ordering key.
type ViewSortV1 struct {
	Field     ViewSortField      `json:"field"`
	Direction ViewSortDirection  `json:"direction"`
	Nulls     ViewNullsPlacement `json:"nulls"`
}

// ViewGroupV1 is the optional single grouping.
type ViewGroupV1 struct {
	Field     ViewGroupField    `json:"field"`
	Direction ViewSortDirection `json:"direction"`
}

// ViewDisplayV1 is presentation only. Nothing here may change which tasks match:
// a column, a layout, or a density that altered membership would make two
// readers of one revision disagree about what the view contains.
type ViewDisplayV1 struct {
	Layout          ViewLayout   `json:"layout"`
	Columns         []ViewColumn `json:"columns"`
	Density         ViewDensity  `json:"density"`
	ShowSubtasks    bool         `json:"show_subtasks,omitempty"`
	ShowEmptyGroups bool         `json:"show_empty_groups,omitempty"`
}

// SavedViewV1 is the closed typed payload of a kind-30910 saved-view entity.
type SavedViewV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Scope, ScopeToken, and ID are the signed identity. They agree with the
	// entity's generic scope and id, with the `d` value, and with
	// ViewCoordinate; a payload that disagrees with the bytes carrying it is
	// refused rather than reconciled.
	Scope      ViewScope `json:"scope"`
	ScopeToken string    `json:"scope_token"`
	ID         string    `json:"id"`
	// ViewCoordinate is the stable identity a task, an intent, or a
	// subscription names. Its author component is the root principal, which
	// need not be the signer of this revision.
	ViewCoordinate string                  `json:"view_coordinate"`
	Action         SavedViewRevisionAction `json:"action"`
	// Owner is the root principal. It always equals ViewCoordinate's author, so
	// it confers nothing on its own: it restates a fact already in the
	// coordinate so a reader that only has the payload cannot guess wrong.
	Owner      string         `json:"owner"`
	Team       string         `json:"team,omitempty"`
	Visibility ViewVisibility `json:"visibility"`

	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	// SourceView and SourceViewEventID are share provenance, set together and
	// only on a share. They are a citation, never a dependency: the shared view
	// carries its own complete filter.
	SourceView        string `json:"source_view,omitempty"`
	SourceViewEventID string `json:"source_view_event_id,omitempty"`

	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// TimeZone is the IANA zone every relative date bound is resolved in.
	TimeZone string `json:"time_zone"`
	// Filter absent means every task in the repository. It is a distinct,
	// documented meaning rather than an empty conjunction, because an AND with
	// no children would be a node that means "true" and a node that means
	// "somebody dropped my predicates" at the same time.
	Filter  *ViewExpressionV1 `json:"filter,omitempty"`
	Sort    []ViewSortV1      `json:"sort,omitempty"`
	Group   *ViewGroupV1      `json:"group,omitempty"`
	Display *ViewDisplayV1    `json:"display,omitempty"`
}

// Deleted reports whether this revision is the terminal tombstone.
func (v SavedViewV1) Deleted() bool { return v.Action == SavedViewActionDelete }

// SavedViewEntityID composes the generic entity id from the scope and the
// stable view id.
//
// The scope prefix is what makes a personal view and a repository view by one
// author distinguishable: both are anchored at the repository, so both carry the
// same generic scope, and without the prefix `view:<repo>:triage` would be one
// replaceable event that two different authorization rules claim to govern.
func SavedViewEntityID(scope ViewScope, id string) (string, error) {
	if !scope.Valid() {
		return "", fmt.Errorf("view scope must be personal, team, or repository")
	}
	if !savedViewIdentifier(id) {
		return "", fmt.Errorf("view id must be a canonical lowercase identifier no longer than %d bytes", MaxSavedViewIdentifierBytes)
	}
	return string(scope) + "." + id, nil
}

// ParseSavedViewEntityID decomposes a generic entity id into its scope and
// stable view id.
func ParseSavedViewEntityID(entityID string) (ViewScope, string, error) {
	prefix, id, found := strings.Cut(entityID, ".")
	if !found {
		return "", "", fmt.Errorf("view entity id must be <scope>.<id>")
	}
	scope := ViewScope(prefix)
	composed, err := SavedViewEntityID(scope, id)
	if err != nil {
		return "", "", err
	}
	if composed != entityID {
		return "", "", fmt.Errorf("view entity id is not canonically composed")
	}
	return scope, id, nil
}

// SavedViewScopeToken returns the canonical scope token for a scope/repository/
// team triple. The token is both the entity's generic scope and its discovery
// anchor, so a client fetching one anchor sees every view addressed to it.
func SavedViewScopeToken(scope ViewScope, repository, team string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("view repository: %w", err)
	}
	switch scope {
	case ViewScopePersonal, ViewScopeRepository:
		if strings.TrimSpace(team) != "" {
			return "", fmt.Errorf("a %s view must not name a team", scope)
		}
		return repository, nil
	case ViewScopeTeam:
		if team == "" || team != strings.TrimSpace(team) {
			return "", fmt.Errorf("a team view must name a canonical team coordinate")
		}
		anchor, err := TeamAnchorRepository(team)
		if err != nil {
			return "", fmt.Errorf("view team: %w", err)
		}
		if anchor != repository {
			return "", fmt.Errorf("view team is not anchored in repository %s", repository)
		}
		return team, nil
	default:
		return "", fmt.Errorf("view scope must be personal, team, or repository")
	}
}

// SavedViewScopeAnchor decomposes a scope/token pair into the repository the
// view is anchored in and the team that governs it, if any.
func SavedViewScopeAnchor(scope ViewScope, scopeToken string) (repository, team string, err error) {
	switch scope {
	case ViewScopePersonal, ViewScopeRepository:
		if err := validateRepositoryCoordinate(scopeToken); err != nil {
			return "", "", fmt.Errorf("view scope_token: %w", err)
		}
		return scopeToken, "", nil
	case ViewScopeTeam:
		anchor, err := TeamAnchorRepository(scopeToken)
		if err != nil {
			return "", "", fmt.Errorf("view scope_token: %w", err)
		}
		return anchor, scopeToken, nil
	default:
		return "", "", fmt.Errorf("view scope must be personal, team, or repository")
	}
}

// SavedViewDValue builds view:<encoded-scope-token>:<scope>.<view-id>.
func SavedViewDValue(scope ViewScope, scopeToken, id string) (string, error) {
	if _, _, err := SavedViewScopeAnchor(scope, scopeToken); err != nil {
		return "", err
	}
	entityID, err := SavedViewEntityID(scope, id)
	if err != nil {
		return "", err
	}
	return EntityDValue(EntitySavedView, scopeToken, entityID)
}

// SavedViewCoordinate builds the addressable kind-30910 coordinate of one
// owner's saved view. Callers never assemble one by hand so a scope token's
// colons stay canonically encoded.
func SavedViewCoordinate(owner string, scope ViewScope, scopeToken, id string) (string, error) {
	entityID, err := SavedViewEntityID(scope, id)
	if err != nil {
		return "", err
	}
	if _, _, err := SavedViewScopeAnchor(scope, scopeToken); err != nil {
		return "", err
	}
	return EntityCoordinate(EntitySavedView, owner, scopeToken, entityID)
}

// ParseSavedViewCoordinate decomposes a saved-view coordinate into every part a
// reader needs before it has the payload: the owner, the scope, the scope token,
// the anchor repository, the governing team, and the stable view id.
func ParseSavedViewCoordinate(coordinate string) (owner string, scope ViewScope, scopeToken, repository, team, id string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	_, scopeToken, entityID, err := parseEntityCoordinate(coordinate, EntitySavedView)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	scope, id, err = ParseSavedViewEntityID(entityID)
	if err != nil {
		return "", "", "", "", "", "", fmt.Errorf("view coordinate id: %w", err)
	}
	repository, team, err = SavedViewScopeAnchor(scope, scopeToken)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	owner = parts[1]
	if len(owner) != 64 || !isHex(owner, 32) || owner != strings.ToLower(owner) {
		return "", "", "", "", "", "", fmt.Errorf("view coordinate owner must be a lowercase public key")
	}
	return owner, scope, scopeToken, repository, team, id, nil
}

// SavedViewCoordinateRepository returns the repository a saved-view coordinate
// is anchored in, whatever its scope.
func SavedViewCoordinateRepository(coordinate string) (string, error) {
	_, _, _, repository, _, _, err := ParseSavedViewCoordinate(coordinate)
	return repository, err
}

// SavedViewAnchor returns the coordinate a saved-view event MUST carry in its
// single `a` tag. It is the scope token in every scope, so the generic entity
// rule -- one `a` tag exactly equal to content scope -- holds for this family
// without exception.
func SavedViewAnchor(payload SavedViewV1) (string, error) {
	return SavedViewScopeToken(payload.Scope, payload.Repository, payload.Team)
}

// CanonicalSavedViewV1 validates a saved-view payload and returns its canonical
// form: every set sorted and duplicate-free, every ordered collection checked
// for duplicates, and every empty collection normalized to absent.
func CanonicalSavedViewV1(input SavedViewV1) (SavedViewV1, error) {
	payload := input
	if payload.Schema != SchemaSavedViewV1 {
		return SavedViewV1{}, fmt.Errorf("saved view schema must be %s", SchemaSavedViewV1)
	}
	if !payload.Action.Valid() {
		return SavedViewV1{}, fmt.Errorf("action must be one of create, share, update, or delete")
	}
	if !payload.Scope.Valid() {
		return SavedViewV1{}, fmt.Errorf("scope must be personal, team, or repository")
	}
	scopeToken, err := SavedViewScopeToken(payload.Scope, payload.Repository, payload.Team)
	if err != nil {
		return SavedViewV1{}, err
	}
	if payload.ScopeToken != scopeToken {
		return SavedViewV1{}, fmt.Errorf("scope_token does not match the view repository and team")
	}
	if !savedViewIdentifier(payload.ID) {
		return SavedViewV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxSavedViewIdentifierBytes)
	}
	visibility, _ := payload.Scope.Visibility()
	if payload.Visibility != visibility {
		return SavedViewV1{}, fmt.Errorf("visibility of a %s view must be %s", payload.Scope, visibility)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return SavedViewV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return SavedViewV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Owner) {
		return SavedViewV1{}, fmt.Errorf("owner must be a lowercase public key")
	}

	owner, coordinateScope, coordinateToken, _, _, coordinateID, err := ParseSavedViewCoordinate(payload.ViewCoordinate)
	if err != nil {
		return SavedViewV1{}, fmt.Errorf("view_coordinate: %w", err)
	}
	if coordinateScope != payload.Scope || coordinateToken != payload.ScopeToken || coordinateID != payload.ID {
		return SavedViewV1{}, fmt.Errorf("view_coordinate does not match the view scope and id")
	}
	if owner != payload.Owner {
		// The coordinate's author is the identity; owner restates it. Letting
		// the two disagree would create a second, unauthenticated owner claim.
		return SavedViewV1{}, fmt.Errorf("owner must be the view_coordinate author")
	}

	if err := canonicalSavedViewLineage(payload); err != nil {
		return SavedViewV1{}, err
	}
	if !savedViewDisplayName(payload.Name) {
		return SavedViewV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxSavedViewNameBytes)
	}
	if payload.Description != "" && !savedViewDescription(payload.Description) {
		return SavedViewV1{}, fmt.Errorf("description must be canonical UTF-8 no longer than %d bytes", MaxSavedViewDescriptionBytes)
	}
	if _, err := savedViewLocation(payload.TimeZone); err != nil {
		return SavedViewV1{}, fmt.Errorf("time_zone: %w", err)
	}

	if payload.Deleted() {
		// A tombstone is a statement that the identity is spent. It carries no
		// question, so it carries no filter, ordering, grouping, or display: a
		// deleted view that still described results would invite a reader to run
		// one.
		if payload.Filter != nil || len(payload.Sort) != 0 || payload.Group != nil || payload.Display != nil {
			return SavedViewV1{}, fmt.Errorf("a delete revision must not carry filter, sort, group, or display")
		}
		if payload.Description != "" {
			return SavedViewV1{}, fmt.Errorf("a delete revision must not carry a description")
		}
	} else {
		filter, err := canonicalSavedViewFilter(payload.Filter, payload.Repository)
		if err != nil {
			return SavedViewV1{}, err
		}
		payload.Filter = filter
		sortKeys, err := canonicalSavedViewSort(payload.Sort)
		if err != nil {
			return SavedViewV1{}, err
		}
		payload.Sort = sortKeys
		if payload.Group != nil {
			if !payload.Group.Field.Valid() {
				return SavedViewV1{}, fmt.Errorf("group.field is unknown")
			}
			if !payload.Group.Direction.Valid() {
				return SavedViewV1{}, fmt.Errorf("group.direction must be asc or desc")
			}
		}
		display, err := canonicalSavedViewDisplay(payload.Display, payload.Group)
		if err != nil {
			return SavedViewV1{}, err
		}
		payload.Display = display
		if err := validateSavedViewRelevanceSort(payload); err != nil {
			return SavedViewV1{}, err
		}
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return SavedViewV1{}, fmt.Errorf("encode saved view: %w", err)
	}
	if len(encoded) > MaxSavedViewPayloadBytes {
		return SavedViewV1{}, fmt.Errorf("saved view payload exceeds %d bytes", MaxSavedViewPayloadBytes)
	}
	return payload, nil
}

// ValidateSavedView reports whether a saved view is valid and already
// canonically ordered. The wire form is required to be canonical so one view has
// one encoding and one digest.
func ValidateSavedView(payload SavedViewV1) error {
	canonical, err := CanonicalSavedViewV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("saved view is not canonically ordered")
	}
	return nil
}

// ValidateSavedViewRevisionSuccession enforces the cross-revision invariants a
// successor must satisfy against the revision it replaces.
//
// Identity, scope, owner, and visibility are immutable: moving a view between
// personal, team, and repository scope changes which rule authorizes it, so it
// is a new identity created by `share`, never an update of an old one.
func ValidateSavedViewRevisionSuccession(previous, next SavedViewV1) error {
	if previous.ViewCoordinate != next.ViewCoordinate {
		return fmt.Errorf("saved view revision changes its stable coordinate")
	}
	if previous.ID != next.ID || previous.Repository != next.Repository ||
		previous.Scope != next.Scope || previous.ScopeToken != next.ScopeToken || previous.Team != next.Team {
		return fmt.Errorf("saved view revision changes its identity")
	}
	if previous.Owner != next.Owner {
		return fmt.Errorf("saved view revision changes its owner")
	}
	if previous.Visibility != next.Visibility {
		return fmt.Errorf("saved view revision changes its visibility")
	}
	if next.Action.Root() {
		return fmt.Errorf("saved view revision %q opens a new lineage and cannot replace a revision", next.Action)
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("saved view revision must name the revision it replaces")
	}
	if previous.Deleted() {
		// Deletion is terminal and irreversible in v1. Admitting a successor
		// would resurrect an identity that readers, intents, and subscriptions
		// have already been told is spent; recreating means a new stable id.
		return fmt.Errorf("saved view is deleted and accepts no further revisions")
	}
	return nil
}

// BuildSavedViewEntity constructs the kind-30910 saved-view entity. Its generic
// scope is the scope token and its generic id is <scope>.<view-id>, so `d` is
// view:<encoded-scope-token>:<scope>.<view-id> and the single `a` tag is the
// scope token.
func BuildSavedViewEntity(payload SavedViewV1) (CollaborationEntity, error) {
	canonical, err := CanonicalSavedViewV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	entityID, err := SavedViewEntityID(canonical.Scope, canonical.ID)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntitySavedView, canonical.ScopeToken, entityID, canonical)
}

// DecodeSavedView strictly decodes a saved-view entity and proves that its
// generic identity agrees with its typed payload.
func DecodeSavedView(entity CollaborationEntity) (SavedViewV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return SavedViewV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntitySavedView {
		return SavedViewV1{}, fmt.Errorf("entity is not a saved view")
	}
	var payload SavedViewV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return SavedViewV1{}, fmt.Errorf("decode saved view: %w", err)
	}
	if err := ValidateSavedView(payload); err != nil {
		return SavedViewV1{}, err
	}
	entityID, err := SavedViewEntityID(payload.Scope, payload.ID)
	if err != nil {
		return SavedViewV1{}, err
	}
	if entity.Scope != payload.ScopeToken || entity.ID != entityID {
		return SavedViewV1{}, fmt.Errorf("saved view entity identity does not match data")
	}
	return payload, nil
}

// SavedViewFilterDigest is the stable identity of one filter subtree: the
// lowercase SHA-256 of its canonical JSON encoding. It orders AND/OR children
// and detects duplicate branches, and it is the value a projection or an
// evaluation evidence record cites when it says "this filter".
func SavedViewFilterDigest(node ViewExpressionV1) (string, error) {
	encoded, err := json.Marshal(node)
	if err != nil {
		return "", fmt.Errorf("encode filter node: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// SavedViewPayloadDigest is the stable identity of one canonical saved-view
// payload. Two revisions with the same digest ask the same question and present
// it the same way.
func SavedViewPayloadDigest(payload SavedViewV1) (string, error) {
	canonical, err := CanonicalSavedViewV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode saved view: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// ResolveViewDateBound resolves one bound against an evaluation instant in a
// view's zone. An absolute bound is returned unchanged; a relative bound names
// the start of a local day offset from the instant's local day.
func ResolveViewDateBound(bound ViewDateBoundV1, at time.Time, location *time.Location) (int64, error) {
	switch {
	case bound.At != nil && bound.RelativeDays != nil:
		return 0, fmt.Errorf("a date bound sets exactly one of at or relative_days")
	case bound.At != nil:
		return *bound.At, nil
	case bound.RelativeDays != nil:
		if location == nil {
			return 0, fmt.Errorf("a relative date bound requires a time zone")
		}
		local := at.In(location)
		year, month, day := local.Date()
		// time.Date normalizes an out-of-range day and picks the offset that
		// actually applies, so a bound that lands on a DST transition resolves
		// to one deterministic instant rather than failing or drifting.
		return time.Date(year, month, day+int(*bound.RelativeDays), 0, 0, 0, 0, location).Unix(), nil
	default:
		return 0, fmt.Errorf("a date bound sets exactly one of at or relative_days")
	}
}

// SavedViewLocation resolves the canonical IANA zone a view resolves relative
// dates in.
func SavedViewLocation(name string) (*time.Location, error) { return savedViewLocation(name) }

// canonicalSavedViewLineage enforces the action/lineage/provenance agreement.
func canonicalSavedViewLineage(payload SavedViewV1) error {
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if payload.Action.Root() && payload.PreviousEventID != "" {
		return fmt.Errorf("a %s revision opens a lineage and must not name a previous_event_id", payload.Action)
	}
	if !payload.Action.Root() && payload.PreviousEventID == "" {
		return fmt.Errorf("a %s revision must name the previous_event_id it replaces", payload.Action)
	}
	switch payload.Action {
	case SavedViewActionCreate:
		if payload.Scope != ViewScopePersonal {
			return fmt.Errorf("create opens a personal view; a %s view is opened by share", payload.Scope)
		}
	case SavedViewActionShare:
		if payload.Scope == ViewScopePersonal {
			return fmt.Errorf("share opens a team or repository view; a personal view is opened by create")
		}
	}
	if payload.SourceView == "" && payload.SourceViewEventID == "" {
		return nil
	}
	if payload.Action != SavedViewActionShare {
		return fmt.Errorf("share provenance belongs only to a share revision")
	}
	if payload.SourceView == "" || payload.SourceViewEventID == "" {
		return fmt.Errorf("source_view and source_view_event_id must be set together")
	}
	sourceRepository, err := SavedViewCoordinateRepository(payload.SourceView)
	if err != nil {
		return fmt.Errorf("source_view: %w", err)
	}
	if sourceRepository != payload.Repository {
		return fmt.Errorf("source_view is not anchored in repository %s", payload.Repository)
	}
	if payload.SourceView == payload.ViewCoordinate {
		return fmt.Errorf("source_view must not name this view")
	}
	if !lowerHexID(payload.SourceViewEventID) {
		return fmt.Errorf("source_view_event_id must be a lowercase event ID")
	}
	return nil
}

// canonicalSavedViewFilter canonicalizes the whole tree and enforces the three
// independent ceilings: bytes, nodes, and depth.
func canonicalSavedViewFilter(input *ViewExpressionV1, repository string) (*ViewExpressionV1, error) {
	if input == nil {
		return nil, nil
	}
	nodes := 0
	canonical, _, err := canonicalSavedViewExpression(*input, repository, 1, &nodes)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("encode filter: %w", err)
	}
	if len(encoded) > MaxSavedViewFilterBytes {
		return nil, fmt.Errorf("filter exceeds %d bytes", MaxSavedViewFilterBytes)
	}
	return &canonical, nil
}

func canonicalSavedViewExpression(node ViewExpressionV1, repository string, depth int, nodes *int) (ViewExpressionV1, string, error) {
	if depth > MaxSavedViewFilterDepth {
		return ViewExpressionV1{}, "", fmt.Errorf("filter exceeds depth %d", MaxSavedViewFilterDepth)
	}
	*nodes++
	if *nodes > MaxSavedViewFilterNodes {
		return ViewExpressionV1{}, "", fmt.Errorf("filter exceeds %d nodes", MaxSavedViewFilterNodes)
	}
	if !node.Kind.Valid() {
		return ViewExpressionV1{}, "", fmt.Errorf("filter node kind %q is unknown", node.Kind)
	}
	canonical := ViewExpressionV1{Kind: node.Kind}
	switch node.Kind {
	case ViewNodeAnd, ViewNodeOr:
		if node.Predicate != nil {
			return ViewExpressionV1{}, "", fmt.Errorf("a %s node must not carry a predicate", node.Kind)
		}
		if len(node.Children) < MinSavedViewBranchChildren || len(node.Children) > MaxSavedViewBranchChildren {
			return ViewExpressionV1{}, "", fmt.Errorf("a %s node must have %d..%d children", node.Kind, MinSavedViewBranchChildren, MaxSavedViewBranchChildren)
		}
		type ordered struct {
			node   ViewExpressionV1
			digest string
		}
		children := make([]ordered, 0, len(node.Children))
		for _, child := range node.Children {
			canonicalChild, digest, err := canonicalSavedViewExpression(child, repository, depth+1, nodes)
			if err != nil {
				return ViewExpressionV1{}, "", err
			}
			children = append(children, ordered{node: canonicalChild, digest: digest})
		}
		sort.SliceStable(children, func(i, j int) bool { return children[i].digest < children[j].digest })
		canonical.Children = make([]ViewExpressionV1, 0, len(children))
		for index, child := range children {
			if index > 0 && children[index-1].digest == child.digest {
				// A repeated branch is either a mistake or an attempt to weight
				// a disjunct. Both are refused: the same question asked twice
				// has no second answer.
				return ViewExpressionV1{}, "", fmt.Errorf("a %s node repeats an identical child", node.Kind)
			}
			canonical.Children = append(canonical.Children, child.node)
		}
	case ViewNodeNot:
		if node.Predicate != nil {
			return ViewExpressionV1{}, "", fmt.Errorf("a not node must not carry a predicate")
		}
		if len(node.Children) != 1 {
			return ViewExpressionV1{}, "", fmt.Errorf("a not node must have exactly one child")
		}
		child, _, err := canonicalSavedViewExpression(node.Children[0], repository, depth+1, nodes)
		if err != nil {
			return ViewExpressionV1{}, "", err
		}
		canonical.Children = []ViewExpressionV1{child}
	case ViewNodePredicate:
		if len(node.Children) != 0 {
			return ViewExpressionV1{}, "", fmt.Errorf("a predicate node must not have children")
		}
		if node.Predicate == nil {
			return ViewExpressionV1{}, "", fmt.Errorf("a predicate node must carry a predicate")
		}
		predicate, err := canonicalSavedViewPredicate(*node.Predicate, repository)
		if err != nil {
			return ViewExpressionV1{}, "", err
		}
		canonical.Predicate = &predicate
	}
	digest, err := SavedViewFilterDigest(canonical)
	if err != nil {
		return ViewExpressionV1{}, "", err
	}
	return canonical, digest, nil
}

func canonicalSavedViewPredicate(input ViewPredicateV1, repository string) (ViewPredicateV1, error) {
	predicate := input
	if !predicate.Field.Valid() {
		return ViewPredicateV1{}, fmt.Errorf("predicate field %q is unknown", predicate.Field)
	}
	if !predicate.Operator.Valid() {
		return ViewPredicateV1{}, fmt.Errorf("predicate operator %q is unknown", predicate.Operator)
	}
	allowed := false
	for _, candidate := range savedViewFieldOperators[predicate.Field] {
		if candidate == predicate.Operator {
			allowed = true
			break
		}
	}
	if !allowed {
		return ViewPredicateV1{}, fmt.Errorf("predicate field %q does not admit operator %q", predicate.Field, predicate.Operator)
	}

	usesValues := false
	usesNumbers := false
	usesTerms := false
	usesRange := false
	usesGraph := predicate.Field.Graph()

	switch predicate.Operator {
	case ViewOperatorIsMissing:
	case ViewOperatorRange:
		usesRange = true
	case ViewOperatorAllTerms:
		usesTerms = true
	case ViewOperatorTraverse:
		usesValues = true
	case ViewOperatorIn, ViewOperatorContainsAll, ViewOperatorContainsAny:
		if predicate.Field == ViewFieldPriority {
			usesNumbers = true
		} else {
			usesValues = true
		}
	}

	if !usesValues && len(predicate.Values) != 0 {
		return ViewPredicateV1{}, fmt.Errorf("%s %s must not carry values", predicate.Field, predicate.Operator)
	}
	if !usesNumbers && len(predicate.Numbers) != 0 {
		return ViewPredicateV1{}, fmt.Errorf("%s %s must not carry numbers", predicate.Field, predicate.Operator)
	}
	if !usesTerms && len(predicate.Terms) != 0 {
		return ViewPredicateV1{}, fmt.Errorf("%s %s must not carry terms", predicate.Field, predicate.Operator)
	}
	if !usesRange && (predicate.From != nil || predicate.To != nil) {
		return ViewPredicateV1{}, fmt.Errorf("%s %s must not carry a date range", predicate.Field, predicate.Operator)
	}
	if !usesGraph && (len(predicate.Relations) != 0 || predicate.Depth != 0) {
		return ViewPredicateV1{}, fmt.Errorf("%s %s must not carry graph traversal fields", predicate.Field, predicate.Operator)
	}

	if usesValues {
		values, err := canonicalSavedViewValues(predicate.Field, predicate.Values, repository)
		if err != nil {
			return ViewPredicateV1{}, err
		}
		predicate.Values = values
	}
	if usesNumbers {
		numbers, err := canonicalSavedViewNumbers(predicate.Numbers)
		if err != nil {
			return ViewPredicateV1{}, err
		}
		predicate.Numbers = numbers
	}
	if usesTerms {
		terms, err := canonicalSavedViewTerms(predicate.Terms)
		if err != nil {
			return ViewPredicateV1{}, err
		}
		predicate.Terms = terms
	}
	if usesRange {
		if err := canonicalSavedViewRange(&predicate); err != nil {
			return ViewPredicateV1{}, err
		}
	}
	if usesGraph {
		if err := canonicalSavedViewGraph(&predicate); err != nil {
			return ViewPredicateV1{}, err
		}
	}
	return predicate, nil
}

func canonicalSavedViewValues(field ViewPredicateField, input []string, repository string) ([]string, error) {
	if len(input) == 0 {
		// An empty value set would make `in` a predicate that is false for
		// everything, which is a filter nobody meant to write and a compiler
		// could easily optimize into the opposite.
		return nil, fmt.Errorf("%s requires at least one value", field)
	}
	if len(input) > MaxSavedViewPredicateValues {
		return nil, fmt.Errorf("%s must carry at most %d values", field, MaxSavedViewPredicateValues)
	}
	values := append([]string(nil), input...)
	sort.Strings(values)
	for index, value := range values {
		if index > 0 && values[index-1] == value {
			return nil, fmt.Errorf("%s repeats value %q", field, value)
		}
		if err := validateSavedViewValue(field, value, repository); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func validateSavedViewValue(field ViewPredicateField, value, repository string) error {
	switch field {
	case ViewFieldStatus, ViewFieldIssueType:
		if !savedViewMatchValue(value) {
			return fmt.Errorf("%s value %q must be canonical lowercase text no longer than %d bytes", field, value, MaxSavedViewMatchValueBytes)
		}
	case ViewFieldStatusCategory:
		if !StatusCategory(value).Valid() {
			return fmt.Errorf("status-category value %q is unknown", value)
		}
	case ViewFieldAssignee, ViewFieldLabels:
		if !savedViewIdentity(value) {
			return fmt.Errorf("%s value %q must be canonical text no longer than %d bytes", field, value, MaxSavedViewMatchValueBytes)
		}
	case ViewFieldProject:
		anchor, err := ProjectCoordinateRepository(value)
		if err != nil {
			return fmt.Errorf("project value: %w", err)
		}
		if anchor != repository {
			return fmt.Errorf("project value %q is not anchored in repository %s", value, repository)
		}
	case ViewFieldCycle:
		anchor, err := CycleCoordinateRepository(value)
		if err != nil {
			return fmt.Errorf("cycle value: %w", err)
		}
		if anchor != repository {
			return fmt.Errorf("cycle value %q is not anchored in repository %s", value, repository)
		}
	case ViewFieldTeam:
		anchor, err := TeamAnchorRepository(value)
		if err != nil {
			return fmt.Errorf("team value: %w", err)
		}
		if anchor != repository {
			return fmt.Errorf("team value %q is not anchored in repository %s", value, repository)
		}
	case ViewFieldDependencyTo:
		if _, err := savedViewGraphTarget(value); err != nil {
			return fmt.Errorf("dependency-to value: %w", err)
		}
	case ViewFieldDependencyFrom, ViewFieldDescendantOf, ViewFieldAncestorOf:
		local, err := savedViewGraphTarget(value)
		if err != nil {
			return fmt.Errorf("%s value: %w", field, err)
		}
		if !local {
			// Only a local task has outgoing edges or a parent in this
			// repository's snapshot, so asking what an external coordinate
			// reaches is a question the facts cannot answer either way.
			return fmt.Errorf("%s value %q must be a local task id", field, value)
		}
	default:
		return fmt.Errorf("field %q does not take string values", field)
	}
	return nil
}

// savedViewGraphTarget classifies a graph target as a local task id or an
// external addressable coordinate. It mirrors the landed dependency target
// rules for the two forms a view may name.
func savedViewGraphTarget(value string) (local bool, err error) {
	if value == "" || value != strings.TrimSpace(value) || !utf8.ValidString(value) ||
		strings.ContainsAny(value, "\x00\r\n\t") {
		return false, fmt.Errorf("target %q is not canonical text", value)
	}
	if strings.Contains(value, ":") {
		if _, err := coordinateKind(value); err != nil {
			return false, fmt.Errorf("target %q is not an addressable coordinate", value)
		}
		return false, nil
	}
	if !validIdentifier(value) {
		return false, fmt.Errorf("target %q is not a task id", value)
	}
	return true, nil
}

func canonicalSavedViewNumbers(input []int32) ([]int32, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("priority in requires at least one value")
	}
	if len(input) > MaxSavedViewPredicateValues {
		return nil, fmt.Errorf("priority in must carry at most %d values", MaxSavedViewPredicateValues)
	}
	numbers := append([]int32(nil), input...)
	sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })
	for index, number := range numbers {
		if index > 0 && numbers[index-1] == number {
			return nil, fmt.Errorf("priority in repeats value %d", number)
		}
		if number < 0 || int(number) > MaxWorkflowPriorityValue {
			return nil, fmt.Errorf("priority value %d is outside P0-P%d", number, MaxWorkflowPriorityValue)
		}
	}
	return numbers, nil
}

func canonicalSavedViewTerms(input []string) ([]string, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("full-text all-terms requires at least one term")
	}
	if len(input) > MaxSavedViewTerms {
		return nil, fmt.Errorf("full-text all-terms must carry at most %d terms", MaxSavedViewTerms)
	}
	terms := append([]string(nil), input...)
	sort.Strings(terms)
	for index, term := range terms {
		if index > 0 && terms[index-1] == term {
			return nil, fmt.Errorf("full-text all-terms repeats term %q", term)
		}
		if utf8.RuneCountInString(term) > MaxSavedViewTermRunes {
			return nil, fmt.Errorf("full-text term %q exceeds %d code points", term, MaxSavedViewTermRunes)
		}
		// A stored term is already normalized. Storing a raw query string would
		// make matching depend on which tokenizer the reader happened to run.
		normalized, err := search.NormalizeQuery(term)
		if err != nil || len(normalized) != 1 || normalized[0] != term {
			return nil, fmt.Errorf("full-text term %q is not a single normalized term", term)
		}
	}
	return terms, nil
}

func canonicalSavedViewRange(predicate *ViewPredicateV1) error {
	if predicate.From == nil && predicate.To == nil {
		return fmt.Errorf("%s range requires at least one bound", predicate.Field)
	}
	for _, side := range []struct {
		name  string
		bound *ViewDateBoundV1
	}{{"from", predicate.From}, {"to", predicate.To}} {
		name, bound := side.name, side.bound
		if bound == nil {
			continue
		}
		switch {
		case bound.At != nil && bound.RelativeDays != nil:
			return fmt.Errorf("%s range %s sets both at and relative_days", predicate.Field, name)
		case bound.At == nil && bound.RelativeDays == nil:
			return fmt.Errorf("%s range %s sets neither at nor relative_days", predicate.Field, name)
		case bound.RelativeDays != nil:
			if *bound.RelativeDays < -MaxSavedViewRelativeDays || *bound.RelativeDays > MaxSavedViewRelativeDays {
				return fmt.Errorf("%s range %s relative_days must be within +/-%d", predicate.Field, name, MaxSavedViewRelativeDays)
			}
		}
	}
	if predicate.From != nil && predicate.To != nil &&
		predicate.From.At != nil && predicate.To.At != nil && *predicate.From.At >= *predicate.To.At {
		return fmt.Errorf("%s range is empty: from must be before to", predicate.Field)
	}
	if predicate.From != nil && predicate.To != nil &&
		predicate.From.RelativeDays != nil && predicate.To.RelativeDays != nil &&
		*predicate.From.RelativeDays >= *predicate.To.RelativeDays {
		return fmt.Errorf("%s range is empty: from must be before to", predicate.Field)
	}
	return nil
}

func canonicalSavedViewGraph(predicate *ViewPredicateV1) error {
	if predicate.Depth < MinSavedViewGraphDepth || predicate.Depth > MaxSavedViewGraphDepth {
		return fmt.Errorf("%s depth must be between %d and %d", predicate.Field, MinSavedViewGraphDepth, MaxSavedViewGraphDepth)
	}
	switch predicate.Field {
	case ViewFieldDependencyTo, ViewFieldDependencyFrom:
		if len(predicate.Relations) == 0 {
			return fmt.Errorf("%s requires at least one relation", predicate.Field)
		}
		if len(predicate.Relations) > len(viewGraphRelations) {
			return fmt.Errorf("%s must carry at most %d relations", predicate.Field, len(viewGraphRelations))
		}
		relations := append([]ViewGraphRelation(nil), predicate.Relations...)
		sort.Slice(relations, func(i, j int) bool { return relations[i] < relations[j] })
		for index, relation := range relations {
			if index > 0 && relations[index-1] == relation {
				return fmt.Errorf("%s repeats relation %q", predicate.Field, relation)
			}
			if !relation.Valid() {
				return fmt.Errorf("%s relation %q is unknown", predicate.Field, relation)
			}
		}
		predicate.Relations = relations
	default:
		if len(predicate.Relations) != 0 {
			// Hierarchy traversal follows the task's scalar parent, which is
			// not an edge in the relation vocabulary; naming relations here
			// would imply a choice the traversal does not have.
			return fmt.Errorf("%s traverses the task hierarchy and takes no relations", predicate.Field)
		}
	}
	if predicate.Field == ViewFieldDependencyTo && predicate.Depth > 1 {
		for _, value := range predicate.Values {
			local, err := savedViewGraphTarget(value)
			if err != nil {
				return err
			}
			if !local {
				// An external coordinate is a leaf: the snapshot records the
				// edge that names it and nothing beyond it, so a transitive
				// question about it could only ever be answered "unknown".
				return fmt.Errorf("dependency-to may name external coordinate %q only at depth 1", value)
			}
		}
	}
	return nil
}

func canonicalSavedViewSort(input []ViewSortV1) ([]ViewSortV1, error) {
	if len(input) == 0 {
		// Absent means the frozen default: updated-at desc nulls-last, then the
		// mandatory task-id tie-break. It is normalized to absent so "the
		// default" has one encoding.
		return nil, nil
	}
	if len(input) > MaxSavedViewSortKeys {
		return nil, fmt.Errorf("sort must carry at most %d keys", MaxSavedViewSortKeys)
	}
	seen := make(map[ViewSortField]struct{}, len(input))
	for _, key := range input {
		if !key.Field.Valid() {
			return nil, fmt.Errorf("sort field %q is unknown", key.Field)
		}
		if !key.Direction.Valid() {
			return nil, fmt.Errorf("sort direction must be asc or desc")
		}
		if !key.Nulls.Valid() {
			return nil, fmt.Errorf("sort nulls must be nulls-first or nulls-last")
		}
		if _, duplicate := seen[key.Field]; duplicate {
			return nil, fmt.Errorf("sort repeats field %q", key.Field)
		}
		seen[key.Field] = struct{}{}
	}
	// Sort keys are ordered semantics, not a set: the order is the meaning, so
	// it is preserved exactly and only checked for duplicates.
	return append([]ViewSortV1(nil), input...), nil
}

func canonicalSavedViewDisplay(display *ViewDisplayV1, group *ViewGroupV1) (*ViewDisplayV1, error) {
	if display == nil {
		return nil, fmt.Errorf("display is required")
	}
	canonical := *display
	if !canonical.Layout.Valid() {
		return nil, fmt.Errorf("display.layout must be list, table, or board")
	}
	if !canonical.Density.Valid() {
		return nil, fmt.Errorf("display.density must be compact or comfortable")
	}
	if len(canonical.Columns) == 0 || len(canonical.Columns) > MaxSavedViewColumns {
		return nil, fmt.Errorf("display.columns must carry 1..%d columns", MaxSavedViewColumns)
	}
	seen := make(map[ViewColumn]struct{}, len(canonical.Columns))
	titles := 0
	for _, column := range canonical.Columns {
		if !column.Valid() {
			return nil, fmt.Errorf("display column %q is unknown", column)
		}
		if _, duplicate := seen[column]; duplicate {
			return nil, fmt.Errorf("display.columns repeats %q", column)
		}
		seen[column] = struct{}{}
		if column == ViewColumnTitle {
			titles++
		}
	}
	if titles != 1 {
		return nil, fmt.Errorf("display.columns must contain title exactly once")
	}
	if canonical.Layout == ViewLayoutBoard && group == nil {
		// A board is columns of groups. Without a grouping there is nothing to
		// make the columns out of, so the layout would silently degrade.
		return nil, fmt.Errorf("a board layout requires a group")
	}
	canonical.Columns = append([]ViewColumn(nil), canonical.Columns...)
	return &canonical, nil
}

// validateSavedViewRelevanceSort enforces the one cross-field rule sorting has:
// relevance is the score of a specific full-text question, so it exists only
// when the filter asks exactly one, and never when that question is negated.
func validateSavedViewRelevanceSort(payload SavedViewV1) error {
	wantsRelevance := false
	for _, key := range payload.Sort {
		if key.Field == ViewSortRelevance {
			wantsRelevance = true
		}
	}
	positive, negative := savedViewFullTextCensus(payload.Filter, false)
	if negative > 0 && wantsRelevance {
		return fmt.Errorf("relevance sort requires a full-text predicate that is not negated")
	}
	if wantsRelevance && positive != 1 {
		return fmt.Errorf("relevance sort requires exactly one positive full-text predicate")
	}
	return nil
}

// SavedViewRelevanceTerms returns the terms of the view's single positive
// full-text predicate, if it has exactly one. Scoring, matched fields, and
// snippets are the answer to one question; a view that asks two full-text
// questions, or asks one only to negate it, has no relevance to report.
func SavedViewRelevanceTerms(payload SavedViewV1) ([]string, bool) {
	positive, _ := savedViewFullTextCensus(payload.Filter, false)
	if positive != 1 {
		return nil, false
	}
	terms := savedViewFirstFullTextTerms(payload.Filter, false)
	if len(terms) == 0 {
		return nil, false
	}
	return append([]string(nil), terms...), true
}

func savedViewFirstFullTextTerms(node *ViewExpressionV1, negated bool) []string {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ViewNodePredicate:
		if !negated && node.Predicate != nil && node.Predicate.Field == ViewFieldFullText {
			return node.Predicate.Terms
		}
	case ViewNodeNot:
		for index := range node.Children {
			if terms := savedViewFirstFullTextTerms(&node.Children[index], !negated); len(terms) != 0 {
				return terms
			}
		}
	default:
		for index := range node.Children {
			if terms := savedViewFirstFullTextTerms(&node.Children[index], negated); len(terms) != 0 {
				return terms
			}
		}
	}
	return nil
}

func savedViewFullTextCensus(node *ViewExpressionV1, negated bool) (positive, negative int) {
	if node == nil {
		return 0, 0
	}
	switch node.Kind {
	case ViewNodePredicate:
		if node.Predicate != nil && node.Predicate.Field == ViewFieldFullText {
			if negated {
				return 0, 1
			}
			return 1, 0
		}
	case ViewNodeNot:
		for index := range node.Children {
			childPositive, childNegative := savedViewFullTextCensus(&node.Children[index], !negated)
			positive += childPositive
			negative += childNegative
		}
	default:
		for index := range node.Children {
			childPositive, childNegative := savedViewFullTextCensus(&node.Children[index], negated)
			positive += childPositive
			negative += childNegative
		}
	}
	return positive, negative
}

// savedViewIdentifier and savedViewDisplayName reuse the team-policy rules; see
// MaxSavedViewIdentifierBytes for why.
func savedViewIdentifier(value string) bool { return teamPolicyIdentifier(value) }

func savedViewDisplayName(value string) bool {
	return len(value) <= MaxSavedViewNameBytes && teamPolicyDisplayName(value)
}

func savedViewDescription(value string) bool {
	if len(value) > MaxSavedViewDescriptionBytes {
		return false
	}
	return value == strings.TrimSpace(value) && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r")
}

// savedViewIdentity bounds a value matched against a task identity or label. It
// is deliberately case-preserving: assignees and labels are recorded as written,
// and lowercasing a stored value here would make a view silently stop matching.
func savedViewIdentity(value string) bool {
	if value == "" || len(value) > MaxSavedViewMatchValueBytes {
		return false
	}
	return value == strings.TrimSpace(value) && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r\n\t")
}

// savedViewMatchValue bounds a value matched against a configured vocabulary
// term -- a workflow state id or an issue type -- which is canonical lowercase.
func savedViewMatchValue(value string) bool {
	return savedViewIdentity(value) && value == strings.ToLower(value)
}

func savedViewLocation(name string) (*time.Location, error) {
	if name == "" {
		return nil, fmt.Errorf("time_zone is required")
	}
	if name != strings.TrimSpace(name) {
		return nil, fmt.Errorf("time_zone must not carry surrounding whitespace")
	}
	if name == "Local" {
		return nil, fmt.Errorf("time_zone must name an IANA zone, not the reader's local zone")
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("time_zone %q is not a known IANA zone", name)
	}
	if location.String() != name {
		return nil, fmt.Errorf("time_zone %q is not canonically named", name)
	}
	return location, nil
}
