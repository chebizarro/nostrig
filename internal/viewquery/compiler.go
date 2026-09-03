// Package viewquery compiles the SQL-expressible subset of a saved-view filter
// into an index query, and reports exactly how much of the question it managed
// to express.
//
// It is an optimization and nothing else. internal/savedview is the semantics:
// a relay-direct client evaluates the same signed AST with no index at all, so
// anything this package produces has to agree with that evaluator or defer to
// it. The contract every caller may rely on is one invariant --
//
//	the compiled query selects a superset of the reference matches
//
// -- plus one refinement: when Capability is CapabilityExact the two sets are
// equal. A predicate this package cannot express is never silently dropped and
// never weakened; it degrades the plan to a prefilter, and the reference
// evaluator decides membership over the candidates.
package viewquery

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Capability states how much of a view's filter the compiled query expresses.
type Capability string

const (
	// CapabilityExact means the compiled query selects exactly the reference
	// matches over settled facts. A caller may still run the evaluator -- for
	// ordering, grouping, scoring, and evidence -- but not to correct
	// membership.
	CapabilityExact Capability = "exact"
	// CapabilityPrefilter means the compiled query selects a superset. Every
	// candidate must be evaluated before it is reported as a match.
	CapabilityPrefilter Capability = "prefilter"
	// CapabilityReferenceOnly means nothing narrowing could be extracted
	// soundly, so the candidate set is the whole repository.
	CapabilityReferenceOnly Capability = "reference-only"
)

// Reason is a stable code explaining why a plan is not exact. Callers act on
// these; they never parse a message.
type Reason string

const (
	// ReasonDisjunction reports an OR that no flat conjunctive query can
	// express. Nothing beneath it may be used to narrow, because a disjunct is
	// not a necessary condition of the whole.
	ReasonDisjunction Reason = "disjunction"
	// ReasonNegation reports a NOT, for the same reason.
	ReasonNegation Reason = "negation"
	// ReasonMissingPredicate reports `is-missing`, which the flat query
	// vocabulary cannot state: an empty value set means "no filter" there, not
	// "the field is empty".
	ReasonMissingPredicate Reason = "missing-predicate"
	// ReasonGraphPredicate reports a dependency or hierarchy traversal. The
	// index holds the edges but the query has no reachability operator.
	ReasonGraphPredicate Reason = "graph-predicate"
	// ReasonRepeatedField reports a second predicate over a field the query can
	// hold only once. The first is kept -- it is still a necessary condition --
	// and the rest are left to the evaluator rather than being intersected into
	// a shape that would be easy to get subtly wrong.
	ReasonRepeatedField Reason = "repeated-field"
	// ReasonRepeatedFullText reports a second full-text predicate. One search
	// query carries one term set.
	ReasonRepeatedFullText Reason = "repeated-full-text"
	// ReasonUnsupportedField reports a predicate this compiler has no mapping
	// for at all. It exists so a field added to the AST later degrades to the
	// reference evaluator instead of being silently ignored.
	ReasonUnsupportedField Reason = "unsupported-field"
)

// Plan is the result of compiling one view at one evaluation instant.
type Plan struct {
	Capability Capability `json:"capability"`
	// Reasons is the sorted unique set of stable codes that kept the plan from
	// being exact. It is empty exactly when Capability is CapabilityExact.
	Reasons []Reason `json:"reasons,omitempty"`
	// Query is the candidate selector. Limit and Cursor are deliberately left
	// zero: paging a candidate set is the caller's decision, and a default page
	// size applied here would silently truncate the input to an evaluation.
	Query indexstore.TaskQuery `json:"query"`
	// Search is set when the view asks exactly one full-text question, and it
	// carries Query as its filter. A caller runs one or the other, never both.
	Search *indexstore.SearchQuery `json:"search,omitempty"`
	// EvaluatedAt is the instant relative date bounds were resolved against. It
	// is part of the plan because the same view compiles to different bounds
	// tomorrow, and a cached plan that forgot this would answer last week's
	// question.
	EvaluatedAt int64 `json:"evaluated_at"`
	// RequiresReference is true whenever the candidates must be filtered by the
	// reference evaluator before they are reported.
	RequiresReference bool `json:"requires_reference"`
}

// Compile analyses a saved view and produces its candidate query.
//
// A deleted view compiles to nothing: a tombstone has no question. A view with
// no filter compiles to the whole repository, exactly, because that is what an
// absent filter means.
func Compile(view protocol.SavedViewV1, at time.Time) (Plan, error) {
	canonical, err := protocol.CanonicalSavedViewV1(view)
	if err != nil {
		return Plan{}, err
	}
	if canonical.Deleted() {
		return Plan{}, fmt.Errorf("a deleted saved view has no query")
	}
	location, err := protocol.SavedViewLocation(canonical.TimeZone)
	if err != nil {
		return Plan{}, err
	}
	instant := at.UTC().Truncate(time.Second)

	state := &compiler{
		query:    indexstore.TaskQuery{Repository: canonical.Repository},
		at:       instant,
		location: location,
		fields:   map[protocol.ViewPredicateField]struct{}{},
		reasons:  map[Reason]struct{}{},
	}
	sound := state.conjuncts(canonical.Filter)

	plan := Plan{Query: state.query, EvaluatedAt: instant.Unix()}
	if state.terms != nil {
		search := indexstore.SearchQuery{Text: strings.Join(state.terms, " "), Filter: state.query}
		plan.Search = &search
	}
	switch {
	case len(state.reasons) == 0 && sound:
		plan.Capability = CapabilityExact
	case state.narrowed:
		plan.Capability = CapabilityPrefilter
		plan.RequiresReference = true
	default:
		plan.Capability = CapabilityReferenceOnly
		plan.RequiresReference = true
	}
	plan.Reasons = sortedReasons(state.reasons)
	return plan, nil
}

type compiler struct {
	query    indexstore.TaskQuery
	at       time.Time
	location *time.Location
	// fields records which predicate fields have already been compiled, because
	// the flat query holds one predicate per field.
	fields   map[protocol.ViewPredicateField]struct{}
	reasons  map[Reason]struct{}
	terms    []string
	narrowed bool
}

// conjuncts walks the positive top-level conjunction and compiles what it can.
// It returns whether the whole filter was expressed.
//
// Nothing beneath an OR or a NOT is ever used to narrow. A disjunct is not a
// necessary condition of the disjunction, and a negated predicate is a
// condition on tasks the query would have to exclude rather than select, so
// extracting either would produce a candidate set that is missing real matches
// -- the one failure a prefilter must never have.
func (c *compiler) conjuncts(node *protocol.ViewExpressionV1) bool {
	if node == nil {
		return true
	}
	switch node.Kind {
	case protocol.ViewNodeAnd:
		expressed := true
		for index := range node.Children {
			if !c.conjuncts(&node.Children[index]) {
				expressed = false
			}
		}
		return expressed
	case protocol.ViewNodeOr:
		c.reasons[ReasonDisjunction] = struct{}{}
		return false
	case protocol.ViewNodeNot:
		c.reasons[ReasonNegation] = struct{}{}
		return false
	default:
		return c.predicate(node.Predicate)
	}
}

func (c *compiler) predicate(predicate *protocol.ViewPredicateV1) bool {
	if predicate == nil {
		c.reasons[ReasonUnsupportedField] = struct{}{}
		return false
	}
	if predicate.Operator == protocol.ViewOperatorIsMissing {
		c.reasons[ReasonMissingPredicate] = struct{}{}
		return false
	}
	if predicate.Field.Graph() {
		c.reasons[ReasonGraphPredicate] = struct{}{}
		return false
	}
	if predicate.Field == protocol.ViewFieldFullText {
		if c.terms != nil {
			c.reasons[ReasonRepeatedFullText] = struct{}{}
			return false
		}
		c.terms = append([]string(nil), predicate.Terms...)
		c.narrowed = true
		return true
	}
	if _, seen := c.fields[predicate.Field]; seen && predicate.Field != protocol.ViewFieldLabels {
		c.reasons[ReasonRepeatedField] = struct{}{}
		return false
	}

	switch predicate.Field {
	case protocol.ViewFieldStatus:
		c.query.Statuses = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldStatusCategory:
		categories := make([]protocol.StatusCategory, 0, len(predicate.Values))
		for _, value := range predicate.Values {
			categories = append(categories, protocol.StatusCategory(value))
		}
		c.query.StatusCategories = categories
	case protocol.ViewFieldAssignee:
		c.query.Assignees = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldPriority:
		c.query.Priorities = append([]int32(nil), predicate.Numbers...)
	case protocol.ViewFieldIssueType:
		c.query.IssueTypes = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldProject:
		c.query.ProjectIDs = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldCycle:
		c.query.CycleIDs = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldTeam:
		c.query.TeamIDs = append([]string(nil), predicate.Values...)
	case protocol.ViewFieldLabels:
		switch predicate.Operator {
		case protocol.ViewOperatorContainsAll:
			// contains-all accumulates: every listed label is its own necessary
			// condition, so two of these are one conjunction the query holds.
			c.query.Labels.All = append(c.query.Labels.All, predicate.Values...)
		default:
			if len(c.query.Labels.Any) != 0 {
				c.reasons[ReasonRepeatedField] = struct{}{}
				return false
			}
			c.query.Labels.Any = append([]string(nil), predicate.Values...)
		}
	case protocol.ViewFieldCreatedAt, protocol.ViewFieldUpdatedAt, protocol.ViewFieldDueAt:
		bounds, err := c.rangeBounds(predicate)
		if err != nil {
			c.reasons[ReasonUnsupportedField] = struct{}{}
			return false
		}
		switch predicate.Field {
		case protocol.ViewFieldCreatedAt:
			c.query.CreatedAt = bounds
		case protocol.ViewFieldUpdatedAt:
			c.query.UpdatedAt = bounds
		default:
			c.query.DueAt = bounds
		}
	default:
		c.reasons[ReasonUnsupportedField] = struct{}{}
		return false
	}
	c.fields[predicate.Field] = struct{}{}
	c.narrowed = true
	return true
}

// rangeBounds converts the AST's half-open [from,to) interval into the store's
// inclusive [min,max] one. Timestamps are whole seconds, so subtracting one
// from the exclusive upper bound is exact rather than approximate -- and it is
// done here, once, rather than being left for each caller to remember.
func (c *compiler) rangeBounds(predicate *protocol.ViewPredicateV1) (indexstore.Int64Range, error) {
	var bounds indexstore.Int64Range
	if predicate.From != nil {
		from, err := protocol.ResolveViewDateBound(*predicate.From, c.at, c.location)
		if err != nil {
			return indexstore.Int64Range{}, err
		}
		value := from
		bounds.Min = &value
	}
	if predicate.To != nil {
		to, err := protocol.ResolveViewDateBound(*predicate.To, c.at, c.location)
		if err != nil {
			return indexstore.Int64Range{}, err
		}
		value := to - 1
		bounds.Max = &value
	}
	if bounds.Min != nil && bounds.Max != nil && *bounds.Min > *bounds.Max {
		return indexstore.Int64Range{}, fmt.Errorf("range resolves to an empty interval")
	}
	return bounds, nil
}

func sortedReasons(reasons map[Reason]struct{}) []Reason {
	if len(reasons) == 0 {
		return nil
	}
	out := make([]Reason, 0, len(reasons))
	for reason := range reasons {
		out = append(out, reason)
	}
	sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })
	return out
}
