package indexer

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The class rule.
//
// Three separate defects have now been the same defect: a collaboration entity
// family that internal/indexer projects, that the entity query plan asks no
// relay for, and that therefore arrives nowhere. nostrig-cog was team policy
// fetched at the wrong anchor. nostrig-psoq was identity fetched at no anchor,
// excused by a design rationale ("Go reaches identity through the coordinator's
// own write path") that described a mechanism which did not exist. nostrig-o447
// was the abuse budget and the retention policy, named at psoq's closure and
// still shipped unfetched.
//
// The standing rule that should have caught all three --
// TestEntityQueryPlanFetchesEveryProjectedFamilyAtItsAnchor -- did not, and the
// reason is worth stating plainly because it is the actual bug being fixed
// here: that rule checks the plan against a HAND-MAINTAINED map. A family added
// to the routing switch and forgotten in the map is a family the rule never
// asks about, so the rule goes on passing while reporting nothing. When
// nostrig-o447 counted, the map held 12 entries against 27 projected families.
// Fifteen of the indexer's projections were outside every check.
//
// So the map is no longer allowed to be a list somebody remembers to update.
// This test reads the routing switch out of verify.go and requires the map to
// be exactly it. Add a family to the switch without adding it here and this
// fails; add it here without a fetcher and the anchor rule fails. There is no
// longer an ordering of edits that lands a projected-but-unfetched family
// quietly.
func TestProjectedEntityFamiliesAreDerivedFromTheRoutingSwitch(t *testing.T) {
	routed := routedEntityFamilies(t)
	if len(routed) == 0 {
		t.Fatal("no routed entity families were found, so this rule is checking nothing")
	}
	for _, entity := range routed {
		if _, declared := projectedEntityFamilies[entity]; !declared {
			t.Errorf("verify.go routes %q to a typed projection but projectedEntityFamilies does not name it, "+
				"so no rule checks whether any query ever fetches it", entity)
		}
	}
	inSwitch := make(map[protocol.EntityType]bool, len(routed))
	for _, entity := range routed {
		inSwitch[entity] = true
	}
	for entity := range projectedEntityFamilies {
		if !inSwitch[entity] {
			t.Errorf("projectedEntityFamilies names %q, which verify.go no longer routes to a projection; "+
				"a stale entry makes this rule assert against a family nothing projects", entity)
		}
	}
}

// routedEntityFamilies reads every collaboration entity family verify.go
// dispatches to a typed projection.
//
// It parses the source rather than consulting a list, because a list is exactly
// what failed. The switch is located by its default clause -- the one that
// answers persistNonMaterialized("unsupported typed entity") -- which is the
// clause that DEFINES the boundary being tested: a family cased above it is
// projected, and a family that falls into it is retained unprojected and waits
// for a binary that understands it. If that clause is ever restructured this
// test fails loudly rather than silently checking nothing, which is the failure
// mode the hand-maintained map did not have.
func routedEntityFamilies(t *testing.T) []protocol.EntityType {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "verify.go", nil, 0)
	if err != nil {
		t.Fatalf("parse verify.go: %v", err)
	}
	values := entityTypeConstants(t)

	var routed []protocol.EntityType
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		switchStmt, ok := node.(*ast.SwitchStmt)
		if !ok || !isEntityDispatchSwitch(switchStmt) {
			return true
		}
		found = true
		for _, statement := range switchStmt.Body.List {
			clause, ok := statement.(*ast.CaseClause)
			if !ok || clause.List == nil {
				continue
			}
			for _, expression := range clause.List {
				name, ok := protocolSelectorName(expression)
				if !ok {
					t.Fatalf("routing switch cases on %T, which this rule cannot read; "+
						"keep the cases plain protocol.EntityX selectors or teach this test the new form", expression)
				}
				value, known := values[name]
				if !known {
					t.Fatalf("routing switch cases on protocol.%s, which is not an EntityType constant", name)
				}
				routed = append(routed, value)
			}
		}
		return false
	})
	if !found {
		t.Fatal("the entity routing switch was not found in verify.go: no switch answers " +
			"persistNonMaterialized for an unsupported typed entity, so this rule can no longer tell " +
			"which families are projected")
	}
	sort.Slice(routed, func(a, b int) bool { return routed[a] < routed[b] })
	return routed
}

// isEntityDispatchSwitch reports whether a switch is the one that routes a
// decoded collaboration entity to its projection, identified by the
// persistNonMaterialized call in its default clause. The other switch on
// body.Type in verify.go extracts anchors and has no default of that shape.
func isEntityDispatchSwitch(switchStmt *ast.SwitchStmt) bool {
	for _, statement := range switchStmt.Body.List {
		clause, ok := statement.(*ast.CaseClause)
		if !ok || clause.List != nil {
			continue
		}
		mentions := false
		for _, node := range clause.Body {
			ast.Inspect(node, func(inner ast.Node) bool {
				if selector, ok := inner.(*ast.SelectorExpr); ok && selector.Sel.Name == "persistNonMaterialized" {
					mentions = true
				}
				return true
			})
		}
		if mentions {
			return true
		}
	}
	return false
}

func protocolSelectorName(expression ast.Expr) (string, bool) {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := selector.X.(*ast.Ident)
	if !ok || pkg.Name != "protocol" {
		return "", false
	}
	return selector.Sel.Name, true
}

// entityTypeConstants reads the EntityType vocabulary out of the protocol
// package's own source, so the identifier a case clause names resolves to the
// topic a relay matches on without this test restating either.
func entityTypeConstants(t *testing.T) map[string]protocol.EntityType {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../protocol/kinds.go", nil, 0)
	if err != nil {
		t.Fatalf("parse protocol/kinds.go: %v", err)
	}
	values := map[string]protocol.EntityType{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.CONST {
			continue
		}
		for _, specification := range general.Specs {
			value, ok := specification.(*ast.ValueSpec)
			if !ok {
				continue
			}
			typeName, ok := value.Type.(*ast.Ident)
			if !ok || typeName.Name != "EntityType" {
				continue
			}
			for index, name := range value.Names {
				if index >= len(value.Values) {
					continue
				}
				literal, ok := value.Values[index].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				unquoted, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", name.Name, err)
				}
				values[name.Name] = protocol.EntityType(unquoted)
			}
		}
	}
	if len(values) == 0 {
		t.Fatal("no EntityType constants were read from protocol/kinds.go")
	}
	return values
}

// Every family the routing switch projects must be one some query in the plan
// actually selects, stated against the switch rather than against the map.
//
// This is deliberately redundant with the anchor rule above it, and the
// redundancy is the point: that rule proves the plan matches the MAP, this one
// proves the plan matches the CODE. A family could otherwise be added to both
// the switch and the map with the wrong anchor and satisfy neither of the
// checks that matter.
func TestEveryRoutedEntityFamilyIsFetchedBySomeQueryInThePlan(t *testing.T) {
	plan, err := EntityQueryPlan(testRepository, EntityScopes{
		Organizations: []string{ruleOrganization(t)}, Teams: []string{ruleTeam(t)},
	}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	asked := map[string]bool{}
	for _, set := range plan {
		for _, filter := range set.Filters {
			for _, topic := range filter.Tags[protocol.TagTopic] {
				asked[topic] = true
			}
		}
	}
	for _, entity := range routedEntityFamilies(t) {
		if !asked[entity.Topic()] {
			t.Errorf("internal/indexer projects %q but no query in the entity plan asks a relay for it, "+
				"so the coordinator publishes it, the relay stores it, and every reader decides as though "+
				"it was never written", entity.Topic())
		}
	}
}
