package viewquery_test

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

// Every degradation reports a stable code. A caller decides whether to widen a
// candidate scan, warn an operator, or fall straight through to the evaluator
// by reading these; a message it had to parse would make that decision fragile.
func TestCapabilityReasonsAreStableAndSpecific(t *testing.T) {
	c := newCorpus(t, 1)
	status := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	})
	cases := map[string]struct {
		filter *protocol.ViewExpressionV1
		want   viewquery.Reason
	}{
		"disjunction": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{
			status, mutate(status, "done"),
		}}, want: viewquery.ReasonDisjunction},
		"negation": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeNot, Children: []protocol.ViewExpressionV1{status}},
			want: viewquery.ReasonNegation},
		"missing predicate": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
			status,
			predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing}),
		}}, want: viewquery.ReasonMissingPredicate},
		"graph predicate": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
			status,
			predicateNode(protocol.ViewPredicateV1{
				Field: protocol.ViewFieldDependencyTo, Operator: protocol.ViewOperatorTraverse,
				Values: []string{"t-000"}, Relations: []protocol.ViewGraphRelation{protocol.ViewRelationBlocks}, Depth: 2,
			}),
		}}, want: viewquery.ReasonGraphPredicate},
		"repeated field": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
			status, mutate(status, "done"),
		}}, want: viewquery.ReasonRepeatedField},
		"repeated full text": {filter: &protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
			predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"relay"}}),
			predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"gap"}}),
		}}, want: viewquery.ReasonRepeatedFullText},
	}
	for name, candidate := range cases {
		t.Run(name, func(t *testing.T) {
			plan, err := viewquery.Compile(c.view(t, candidate.filter), c.at)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, reason := range plan.Reasons {
				if reason == candidate.want {
					found = true
				}
			}
			if !found {
				t.Fatalf("reasons = %v, want %q", plan.Reasons, candidate.want)
			}
			if !plan.RequiresReference {
				t.Fatal("a degraded plan did not ask for the evaluator")
			}
		})
	}
}

// A conjunction keeps the narrowing it can express even when a sibling forces a
// fallback: the compilable half is still a necessary condition, and throwing it
// away would turn every mixed filter into a repository scan.
func TestPrefilterKeepsWhatItCanExpress(t *testing.T) {
	c := newCorpus(t, 1)
	filter := &protocol.ViewExpressionV1{Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing}),
	}}
	plan, err := viewquery.Compile(c.view(t, filter), c.at)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Capability != viewquery.CapabilityPrefilter {
		t.Fatalf("capability = %q", plan.Capability)
	}
	if len(plan.Query.Statuses) != 1 || plan.Query.Statuses[0] != "todo" {
		t.Fatalf("prefilter dropped the expressible half: %+v", plan.Query)
	}
	// Nothing about the unexpressible half may leak into the query: an assignee
	// filter here would select the wrong rows outright.
	if len(plan.Query.Assignees) != 0 {
		t.Fatalf("prefilter invented an assignee predicate: %+v", plan.Query)
	}
	// Paging is the caller's decision; a default page size applied here would
	// silently truncate the input to an evaluation.
	if plan.Query.Limit != 0 || plan.Query.Cursor != "" {
		t.Fatalf("plan pre-empted paging: limit=%d cursor=%q", plan.Query.Limit, plan.Query.Cursor)
	}
}

// Nothing beneath an OR or a NOT may narrow, even when it looks like an
// ordinary predicate. A disjunct is not a necessary condition, so extracting it
// would produce a candidate set missing real matches -- the one failure a
// prefilter must never have.
func TestDisjunctsNeverNarrow(t *testing.T) {
	c := newCorpus(t, 1)
	filter := &protocol.ViewExpressionV1{Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"}}),
		predicateNode(protocol.ViewPredicateV1{Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0}}),
	}}
	plan, err := viewquery.Compile(c.view(t, filter), c.at)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Capability != viewquery.CapabilityReferenceOnly {
		t.Fatalf("capability = %q", plan.Capability)
	}
	if len(plan.Query.Statuses) != 0 || len(plan.Query.Priorities) != 0 {
		t.Fatalf("a disjunct narrowed the candidate set: %+v", plan.Query)
	}
	if plan.Query.Repository != c.repository {
		t.Fatalf("a reference-only plan must still scope to its repository: %+v", plan.Query)
	}
}
