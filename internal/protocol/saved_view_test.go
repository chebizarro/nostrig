package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

type savedViewFixture struct {
	owner        string
	other        string
	repository   string
	otherRepo    string
	policy       string
	policyEvent  string
	organization string
	team         string
	foreignTeam  string
	personal     string
	teamView     string
	repoView     string
	project      string
	cycle        string
}

func newSavedViewFixture(t *testing.T) savedViewFixture {
	t.Helper()
	f := savedViewFixture{
		owner:       strings.Repeat("a", 64),
		other:       strings.Repeat("b", 64),
		policyEvent: strings.Repeat("c", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	f.otherRepo = "30617:" + f.owner + ":other"
	policyD, err := EntityDValue(EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = EntityCoordinate(EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = EntityCoordinate(EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	foreignOrganization, err := EntityCoordinate(EntityOrganization, f.owner, f.otherRepo, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if f.foreignTeam, err = EntityCoordinate(EntityTeam, f.owner, foreignOrganization, "boats"); err != nil {
		t.Fatal(err)
	}
	if f.personal, err = SavedViewCoordinate(f.owner, ViewScopePersonal, f.repository, "my-work"); err != nil {
		t.Fatal(err)
	}
	if f.teamView, err = SavedViewCoordinate(f.owner, ViewScopeTeam, f.team, "sprint"); err != nil {
		t.Fatal(err)
	}
	if f.repoView, err = SavedViewCoordinate(f.owner, ViewScopeRepository, f.repository, "all-open"); err != nil {
		t.Fatal(err)
	}
	if f.project, err = ProjectCoordinate(EntityProject, f.owner, f.repository, "apollo"); err != nil {
		t.Fatal(err)
	}
	if f.cycle, err = CycleCoordinate(f.owner, f.repository, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	return f
}

func predicateNode(predicate ViewPredicateV1) ViewExpressionV1 {
	return ViewExpressionV1{Kind: ViewNodePredicate, Predicate: &predicate}
}

func statusPredicate(values ...string) ViewExpressionV1 {
	return predicateNode(ViewPredicateV1{Field: ViewFieldStatus, Operator: ViewOperatorIn, Values: values})
}

func (f savedViewFixture) display() *ViewDisplayV1 {
	return &ViewDisplayV1{
		Layout:  ViewLayoutList,
		Columns: []ViewColumn{ViewColumnTitle, ViewColumnStatus, ViewColumnAssignee},
		Density: ViewDensityComfortable,
	}
}

// personal returns a valid personal view: the shape every other case mutates.
func (f savedViewFixture) personalPayload() SavedViewV1 {
	filter := statusPredicate("in-progress", "todo")
	return SavedViewV1{
		Schema:         SchemaSavedViewV1,
		Repository:     f.repository,
		Scope:          ViewScopePersonal,
		ScopeToken:     f.repository,
		ID:             "my-work",
		ViewCoordinate: f.personal,
		Action:         SavedViewActionCreate,
		Owner:          f.owner,
		Visibility:     ViewVisibilityPersonal,
		Policy:         f.policy,
		PolicyEventID:  f.policyEvent,
		Name:           "My work",
		TimeZone:       "America/Vancouver",
		Filter:         &filter,
		Sort:           []ViewSortV1{{Field: ViewSortUpdatedAt, Direction: ViewSortDescending, Nulls: ViewNullsLast}},
		Display:        f.display(),
	}
}

func (f savedViewFixture) teamPayload() SavedViewV1 {
	payload := f.personalPayload()
	payload.Scope = ViewScopeTeam
	payload.ScopeToken = f.team
	payload.Team = f.team
	payload.Visibility = ViewVisibilityTeam
	payload.ID = "sprint"
	payload.ViewCoordinate = f.teamView
	payload.Action = SavedViewActionShare
	payload.Name = "Sprint board"
	return payload
}

func (f savedViewFixture) repositoryPayload() SavedViewV1 {
	payload := f.personalPayload()
	payload.Scope = ViewScopeRepository
	payload.ScopeToken = f.repository
	payload.Visibility = ViewVisibilityRepository
	payload.ID = "all-open"
	payload.ViewCoordinate = f.repoView
	payload.Action = SavedViewActionShare
	payload.Name = "All open"
	return payload
}

// A personal view is anchored at its repository so a relay-direct client finds
// it in the repository round it already runs -- and the scope prefix in the
// entity id is what keeps that anchoring from colliding a personal view with a
// repository-wide one published by the same author under the same name.
func TestSavedViewIdentityIsScopedAndRepositoryDiscoverable(t *testing.T) {
	f := newSavedViewFixture(t)
	for _, payload := range []SavedViewV1{f.personalPayload(), f.teamPayload(), f.repositoryPayload()} {
		anchor, err := SavedViewAnchor(payload)
		if err != nil {
			t.Fatal(err)
		}
		if anchor != payload.ScopeToken {
			t.Fatalf("%s anchor = %q, want the scope token %q", payload.Scope, anchor, payload.ScopeToken)
		}
		entity, err := BuildSavedViewEntity(payload)
		if err != nil {
			t.Fatal(err)
		}
		if entity.Scope != anchor {
			t.Fatalf("%s entity scope %q is not its anchor", payload.Scope, entity.Scope)
		}
		d, err := SavedViewDValue(payload.Scope, payload.ScopeToken, payload.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(d, "view:") || !strings.HasSuffix(d, ":"+string(payload.Scope)+"."+payload.ID) {
			t.Fatalf("d value %q is not view:<scope-token>:<scope>.<id>", d)
		}
		decoded, err := DecodeSavedView(entity)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded, payload) {
			t.Fatal("decoding a built saved view did not round-trip")
		}
		owner, scope, token, repository, team, id, err := ParseSavedViewCoordinate(payload.ViewCoordinate)
		if err != nil {
			t.Fatal(err)
		}
		if owner != payload.Owner || scope != payload.Scope || token != payload.ScopeToken ||
			repository != payload.Repository || team != payload.Team || id != payload.ID {
			t.Fatalf("coordinate %q did not decompose to its own identity", payload.ViewCoordinate)
		}
	}

	// The collision this design exists to prevent: one author, one repository
	// anchor, one chosen name, two different authorization rules.
	personal, err := SavedViewDValue(ViewScopePersonal, f.repository, "triage")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := SavedViewDValue(ViewScopeRepository, f.repository, "triage")
	if err != nil {
		t.Fatal(err)
	}
	if personal == repository {
		t.Fatal("a personal and a repository view with one id share a replaceable identity")
	}
}

// The canonical form is order-independent: two clients that build the same
// question with their AND children in different orders sign the same bytes, so
// one filter has one digest everywhere.
func TestSavedViewFilterCanonicalOrderingIsPermutationIndependent(t *testing.T) {
	f := newSavedViewFixture(t)
	first := statusPredicate("todo")
	second := predicateNode(ViewPredicateV1{Field: ViewFieldPriority, Operator: ViewOperatorIn, Numbers: []int32{2, 1}})
	third := predicateNode(ViewPredicateV1{Field: ViewFieldLabels, Operator: ViewOperatorContainsAny, Values: []string{"ops", "bug"}})

	forward := f.personalPayload()
	forward.Filter = &ViewExpressionV1{Kind: ViewNodeAnd, Children: []ViewExpressionV1{first, second, third}}
	backward := f.personalPayload()
	backward.Filter = &ViewExpressionV1{Kind: ViewNodeAnd, Children: []ViewExpressionV1{third, second, first}}

	left, err := CanonicalSavedViewV1(forward)
	if err != nil {
		t.Fatal(err)
	}
	right, err := CanonicalSavedViewV1(backward)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(left, right) {
		t.Fatal("two permutations of one filter canonicalized differently")
	}
	leftDigest, err := SavedViewPayloadDigest(left)
	if err != nil {
		t.Fatal(err)
	}
	rightDigest, err := SavedViewPayloadDigest(right)
	if err != nil {
		t.Fatal(err)
	}
	if leftDigest != rightDigest {
		t.Fatal("one filter produced two digests")
	}
	// Sets are sorted; the ordered collections keep their order.
	if !reflect.DeepEqual(left.Filter.Children[0].Predicate.Values, []string{"bug", "ops"}) &&
		!reflect.DeepEqual(left.Filter.Children[1].Predicate.Values, []string{"bug", "ops"}) &&
		!reflect.DeepEqual(left.Filter.Children[2].Predicate.Values, []string{"bug", "ops"}) {
		t.Fatal("a predicate value set was not sorted")
	}
	if err := ValidateSavedView(forward); err == nil {
		t.Fatal("a non-canonically ordered view was accepted on the wire")
	}
	if err := ValidateSavedView(left); err != nil {
		t.Fatalf("a canonical view was rejected: %v", err)
	}
}

func TestSavedViewRejectsMalformedPayloads(t *testing.T) {
	f := newSavedViewFixture(t)
	deep := func(depth int) *ViewExpressionV1 {
		node := statusPredicate("todo")
		for level := 0; level < depth; level++ {
			node = ViewExpressionV1{Kind: ViewNodeNot, Children: []ViewExpressionV1{node}}
		}
		return &node
	}
	relative := func(days int32) *ViewDateBoundV1 { return &ViewDateBoundV1{RelativeDays: &days} }
	absolute := func(at int64) *ViewDateBoundV1 { return &ViewDateBoundV1{At: &at} }

	cases := map[string]func(*SavedViewV1){
		"unknown schema":                  func(v *SavedViewV1) { v.Schema = "manifest.saved-view.v2" },
		"unknown action":                  func(v *SavedViewV1) { v.Action = "archive" },
		"unknown scope":                   func(v *SavedViewV1) { v.Scope = "global" },
		"scope token disagrees":           func(v *SavedViewV1) { v.ScopeToken = f.otherRepo },
		"personal view naming a team":     func(v *SavedViewV1) { v.Team = f.team },
		"visibility disagrees with scope": func(v *SavedViewV1) { v.Visibility = ViewVisibilityRepository },
		"owner is not the coordinate author": func(v *SavedViewV1) {
			v.Owner = f.other
		},
		"coordinate names another view": func(v *SavedViewV1) { v.ViewCoordinate = f.repoView },
		"create on a repository scope": func(v *SavedViewV1) {
			v.Scope = ViewScopeRepository
			v.Visibility = ViewVisibilityRepository
			v.ID = "all-open"
			v.ViewCoordinate = f.repoView
		},
		"root revision naming a predecessor": func(v *SavedViewV1) { v.PreviousEventID = strings.Repeat("d", 64) },
		"share provenance on a create":       func(v *SavedViewV1) { v.SourceView = f.repoView; v.SourceViewEventID = strings.Repeat("d", 64) },
		"policy of another repository":       func(v *SavedViewV1) { v.Policy = strings.Replace(v.Policy, "manifest", "other", 1) },
		"empty name":                         func(v *SavedViewV1) { v.Name = "" },
		"oversized name":                     func(v *SavedViewV1) { v.Name = strings.Repeat("n", MaxSavedViewNameBytes+1) },
		"local time zone":                    func(v *SavedViewV1) { v.TimeZone = "Local" },
		"abbreviated time zone":              func(v *SavedViewV1) { v.TimeZone = "PST" },
		"missing time zone":                  func(v *SavedViewV1) { v.TimeZone = "" },
		"missing display":                    func(v *SavedViewV1) { v.Display = nil },
		"display without a title column": func(v *SavedViewV1) {
			v.Display.Columns = []ViewColumn{ViewColumnStatus}
		},
		"display repeating a column": func(v *SavedViewV1) {
			v.Display.Columns = []ViewColumn{ViewColumnTitle, ViewColumnStatus, ViewColumnStatus}
		},
		"unknown display column": func(v *SavedViewV1) {
			v.Display.Columns = []ViewColumn{ViewColumnTitle, "burndown"}
		},
		"board layout without a group": func(v *SavedViewV1) { v.Display.Layout = ViewLayoutBoard },
		"sort repeating a field": func(v *SavedViewV1) {
			v.Sort = []ViewSortV1{
				{Field: ViewSortUpdatedAt, Direction: ViewSortAscending, Nulls: ViewNullsLast},
				{Field: ViewSortUpdatedAt, Direction: ViewSortDescending, Nulls: ViewNullsLast},
			}
		},
		"sort without a nulls placement": func(v *SavedViewV1) {
			v.Sort = []ViewSortV1{{Field: ViewSortDueAt, Direction: ViewSortAscending}}
		},
		"too many sort keys": func(v *SavedViewV1) {
			v.Sort = []ViewSortV1{
				{Field: ViewSortDueAt, Direction: ViewSortAscending, Nulls: ViewNullsLast},
				{Field: ViewSortPriority, Direction: ViewSortAscending, Nulls: ViewNullsLast},
				{Field: ViewSortStatus, Direction: ViewSortAscending, Nulls: ViewNullsLast},
				{Field: ViewSortTitle, Direction: ViewSortAscending, Nulls: ViewNullsLast},
			}
		},
		"relevance sort without a full-text predicate": func(v *SavedViewV1) {
			v.Sort = []ViewSortV1{{Field: ViewSortRelevance, Direction: ViewSortDescending, Nulls: ViewNullsLast}}
		},
		"relevance sort over a negated search": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: ViewNodeNot, Children: []ViewExpressionV1{
				predicateNode(ViewPredicateV1{Field: ViewFieldFullText, Operator: ViewOperatorAllTerms, Terms: []string{"relay"}}),
			}}
			v.Filter = &node
			v.Sort = []ViewSortV1{{Field: ViewSortRelevance, Direction: ViewSortDescending, Nulls: ViewNullsLast}}
		},
		"and node with one child": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: ViewNodeAnd, Children: []ViewExpressionV1{statusPredicate("todo")}}
			v.Filter = &node
		},
		"and node repeating a child": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: ViewNodeAnd, Children: []ViewExpressionV1{statusPredicate("todo"), statusPredicate("todo")}}
			v.Filter = &node
		},
		"not node with two children": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: ViewNodeNot, Children: []ViewExpressionV1{statusPredicate("todo"), statusPredicate("done")}}
			v.Filter = &node
		},
		"predicate node with children": func(v *SavedViewV1) {
			node := statusPredicate("todo")
			node.Children = []ViewExpressionV1{statusPredicate("done")}
			v.Filter = &node
		},
		"branch node carrying a predicate": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: ViewNodeAnd, Children: []ViewExpressionV1{statusPredicate("todo"), statusPredicate("done")}}
			node.Predicate = &ViewPredicateV1{Field: ViewFieldStatus, Operator: ViewOperatorIn, Values: []string{"todo"}}
			v.Filter = &node
		},
		"unknown node kind": func(v *SavedViewV1) {
			node := ViewExpressionV1{Kind: "xor", Children: []ViewExpressionV1{statusPredicate("todo"), statusPredicate("done")}}
			v.Filter = &node
		},
		"filter deeper than the limit": func(v *SavedViewV1) { v.Filter = deep(MaxSavedViewFilterDepth + 1) },
		"unknown predicate field": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: "estimate", Operator: ViewOperatorIn, Values: []string{"3"}})
			v.Filter = &node
		},
		"operator the field does not admit": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldStatus, Operator: ViewOperatorIsMissing})
			v.Filter = &node
		},
		"empty value set": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldStatus, Operator: ViewOperatorIn})
			v.Filter = &node
		},
		"repeated value":         func(v *SavedViewV1) { v.Filter = ptr(statusPredicate("todo", "todo")) },
		"uppercase status value": func(v *SavedViewV1) { v.Filter = ptr(statusPredicate("Todo")) },
		"unknown status category": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldStatusCategory, Operator: ViewOperatorIn, Values: []string{"parked"}})
			v.Filter = &node
		},
		"priority outside P0-P4": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldPriority, Operator: ViewOperatorIn, Numbers: []int32{9}})
			v.Filter = &node
		},
		"priority carrying string values": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldPriority, Operator: ViewOperatorIn, Values: []string{"2"}})
			v.Filter = &node
		},
		"project of another repository": func(v *SavedViewV1) {
			other, err := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "apollo")
			if err != nil {
				t.Fatal(err)
			}
			node := predicateNode(ViewPredicateV1{Field: ViewFieldProject, Operator: ViewOperatorIn, Values: []string{other}})
			v.Filter = &node
		},
		"team of another repository": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldTeam, Operator: ViewOperatorIn, Values: []string{f.foreignTeam}})
			v.Filter = &node
		},
		"cycle that is not a coordinate": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldCycle, Operator: ViewOperatorIn, Values: []string{"c-2026-01"}})
			v.Filter = &node
		},
		"unnormalized full-text term": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldFullText, Operator: ViewOperatorAllTerms, Terms: []string{"Relay Gap"}})
			v.Filter = &node
		},
		"full-text carrying query syntax": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldFullText, Operator: ViewOperatorAllTerms, Terms: []string{"relay OR gap"}})
			v.Filter = &node
		},
		"range with no bounds": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDueAt, Operator: ViewOperatorRange})
			v.Filter = &node
		},
		"bound setting both forms": func(v *SavedViewV1) {
			at := int64(1_700_000_000)
			days := int32(1)
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDueAt, Operator: ViewOperatorRange,
				From: &ViewDateBoundV1{At: &at, RelativeDays: &days}})
			v.Filter = &node
		},
		"empty absolute interval": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDueAt, Operator: ViewOperatorRange,
				From: absolute(1_700_000_001), To: absolute(1_700_000_000)})
			v.Filter = &node
		},
		"empty relative interval": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDueAt, Operator: ViewOperatorRange,
				From: relative(7), To: relative(0)})
			v.Filter = &node
		},
		"relative bound beyond the limit": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDueAt, Operator: ViewOperatorRange,
				From: relative(MaxSavedViewRelativeDays + 1)})
			v.Filter = &node
		},
		"graph predicate without relations": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyTo, Operator: ViewOperatorTraverse,
				Values: []string{"task-1"}, Depth: 1})
			v.Filter = &node
		},
		"graph predicate without depth": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyTo, Operator: ViewOperatorTraverse,
				Values: []string{"task-1"}, Relations: []ViewGraphRelation{ViewRelationBlocks}})
			v.Filter = &node
		},
		"graph depth beyond the limit": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyTo, Operator: ViewOperatorTraverse,
				Values: []string{"task-1"}, Relations: []ViewGraphRelation{ViewRelationBlocks}, Depth: MaxSavedViewGraphDepth + 1})
			v.Filter = &node
		},
		"unknown relation": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyTo, Operator: ViewOperatorTraverse,
				Values: []string{"task-1"}, Relations: []ViewGraphRelation{"mentions"}, Depth: 1})
			v.Filter = &node
		},
		"hierarchy predicate carrying relations": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDescendantOf, Operator: ViewOperatorTraverse,
				Values: []string{"task-1"}, Relations: []ViewGraphRelation{ViewRelationParentChild}, Depth: 2})
			v.Filter = &node
		},
		"external coordinate beyond a direct edge": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyTo, Operator: ViewOperatorTraverse,
				Values: []string{f.project}, Relations: []ViewGraphRelation{ViewRelationBlocks}, Depth: 3})
			v.Filter = &node
		},
		"external coordinate as a dependency source": func(v *SavedViewV1) {
			node := predicateNode(ViewPredicateV1{Field: ViewFieldDependencyFrom, Operator: ViewOperatorTraverse,
				Values: []string{f.project}, Relations: []ViewGraphRelation{ViewRelationBlocks}, Depth: 1})
			v.Filter = &node
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.personalPayload()
			mutate(&payload)
			if _, err := CanonicalSavedViewV1(payload); err == nil {
				t.Fatal("a malformed saved view was accepted")
			}
		})
	}
}

// A share carries its own complete question. Its provenance pin is a citation
// and both halves are required together, so a reader can always fetch the exact
// revision it claims to descend from -- or nothing at all.
func TestSavedViewShareProvenanceIsPinnedTogether(t *testing.T) {
	f := newSavedViewFixture(t)
	valid := f.teamPayload()
	valid.SourceView = f.personal
	valid.SourceViewEventID = strings.Repeat("d", 64)
	if _, err := CanonicalSavedViewV1(valid); err != nil {
		t.Fatalf("a share with complete provenance was rejected: %v", err)
	}
	half := f.teamPayload()
	half.SourceView = f.personal
	if _, err := CanonicalSavedViewV1(half); err == nil {
		t.Fatal("a share naming a source with no revision was accepted")
	}
	foreign := f.teamPayload()
	foreign.SourceViewEventID = strings.Repeat("d", 64)
	other, err := SavedViewCoordinate(f.owner, ViewScopePersonal, f.otherRepo, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	foreign.SourceView = other
	if _, err := CanonicalSavedViewV1(foreign); err == nil {
		t.Fatal("a share citing a view in another repository was accepted")
	}
}

// A tombstone says the identity is spent and nothing else. It carries no
// question, and nothing succeeds it: recreating means a new stable id.
func TestSavedViewDeletionIsTerminalAndEmpty(t *testing.T) {
	f := newSavedViewFixture(t)
	previous := f.personalPayload()
	previous.PreviousEventID = ""

	tombstone := f.personalPayload()
	tombstone.Action = SavedViewActionDelete
	tombstone.PreviousEventID = strings.Repeat("d", 64)
	tombstone.Filter = nil
	tombstone.Sort = nil
	tombstone.Display = nil
	if err := ValidateSavedView(tombstone); err != nil {
		t.Fatalf("a tombstone was rejected: %v", err)
	}
	if err := ValidateSavedViewRevisionSuccession(previous, tombstone); err != nil {
		t.Fatalf("deleting a live view was refused: %v", err)
	}

	withFilter := tombstone
	filter := statusPredicate("todo")
	withFilter.Filter = &filter
	if err := ValidateSavedView(withFilter); err == nil {
		t.Fatal("a tombstone carrying a filter was accepted")
	}

	successor := f.personalPayload()
	successor.Action = SavedViewActionUpdate
	successor.PreviousEventID = strings.Repeat("e", 64)
	if err := ValidateSavedViewRevisionSuccession(tombstone, successor); err == nil {
		t.Fatal("a deleted view accepted a successor")
	}
}

// Identity, scope, owner, and visibility are immutable across revisions:
// re-scoping a view changes which rule authorizes it, so it is a new identity
// created by share and never an update.
func TestSavedViewSuccessionFreezesIdentity(t *testing.T) {
	f := newSavedViewFixture(t)
	previous := f.personalPayload()
	base := f.personalPayload()
	base.Action = SavedViewActionUpdate
	base.PreviousEventID = strings.Repeat("d", 64)

	if err := ValidateSavedViewRevisionSuccession(previous, base); err != nil {
		t.Fatalf("an ordinary update was refused: %v", err)
	}
	renamed := base
	renamed.Name = "My work, revised"
	if err := ValidateSavedViewRevisionSuccession(previous, renamed); err != nil {
		t.Fatalf("renaming a view was refused: %v", err)
	}

	cases := map[string]func(*SavedViewV1){
		"changed owner":      func(v *SavedViewV1) { v.Owner = f.other },
		"changed id":         func(v *SavedViewV1) { v.ID = "other" },
		"changed repository": func(v *SavedViewV1) { v.Repository = f.otherRepo },
		"changed scope": func(v *SavedViewV1) {
			v.Scope = ViewScopeRepository
			v.Visibility = ViewVisibilityRepository
		},
		"changed visibility":  func(v *SavedViewV1) { v.Visibility = ViewVisibilityTeam },
		"root as a successor": func(v *SavedViewV1) { v.Action = SavedViewActionCreate },
		"no predecessor named": func(v *SavedViewV1) {
			v.PreviousEventID = ""
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			next := base
			mutate(&next)
			if err := ValidateSavedViewRevisionSuccession(previous, next); err == nil {
				t.Fatal("an illegal succession was accepted")
			}
		})
	}
}

// Kind-30910 validation routes saved views through the typed decoder, and the
// two tags a relay-direct client actually queries -- topic and address -- must
// name the family and its own anchor.
func TestSavedViewEntityEventValidationIsTyped(t *testing.T) {
	f := newSavedViewFixture(t)
	entity, err := BuildSavedViewEntity(f.teamPayload())
	if err != nil {
		t.Fatal(err)
	}
	event := tpEntityEvent(t, entity, f.owner)
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("a valid saved view entity was rejected: %v", err)
	}

	untyped := entity
	untyped.Data = json.RawMessage(`{"anything":true}`)
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, untyped, f.owner)); err == nil {
		t.Fatal("an untyped saved view payload was accepted")
	}

	unknownField := tpEntityEvent(t, entity, f.owner)
	unknownField.Content = strings.Replace(unknownField.Content, `"name":"Sprint board"`, `"name":"Sprint board","pinned":true`, 1)
	if _, err := ValidateCollaborationEntityEvent(unknownField); err == nil {
		t.Fatal("an unknown saved view payload field was accepted")
	}

	wrongTopic := tpEntityEvent(t, entity, f.owner)
	for index, tag := range wrongTopic.Tags {
		if tag[0] == TagTopic {
			wrongTopic.Tags[index] = gonostr.Tag{TagTopic, EntityCycle.Topic()}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongTopic); err == nil {
		t.Fatal("a saved view published under another topic was accepted")
	}

	wrongAddress := tpEntityEvent(t, entity, f.owner)
	for index, tag := range wrongAddress.Tags {
		if tag[0] == TagAddress {
			wrongAddress.Tags[index] = gonostr.Tag{TagAddress, f.repository}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongAddress); err == nil {
		t.Fatal("a team view addressed at its repository was accepted")
	}
}

// A personal view is discovered at the repository anchor, which is exactly what
// makes relay-direct personal views possible without a per-user index.
func TestPersonalAndRepositoryViewsAnchorAtTheRepository(t *testing.T) {
	f := newSavedViewFixture(t)
	for _, payload := range []SavedViewV1{f.personalPayload(), f.repositoryPayload()} {
		entity, err := BuildSavedViewEntity(payload)
		if err != nil {
			t.Fatal(err)
		}
		event := tpEntityEvent(t, entity, f.owner)
		if _, err := ValidateCollaborationEntityEvent(event); err != nil {
			t.Fatalf("%s view rejected: %v", payload.Scope, err)
		}
		addresses := tagValues(event, TagAddress)
		if len(addresses) != 1 || addresses[0] != f.repository {
			t.Fatalf("%s view is anchored at %v, not the repository", payload.Scope, addresses)
		}
	}
}

// The closed vocabularies are complete and sorted, so documentation and
// consumers can be checked against them rather than a hand-kept copy.
func TestSavedViewVocabulariesAreClosedAndSorted(t *testing.T) {
	if len(SavedViewRevisionActions()) != 4 {
		t.Fatalf("actions = %v", SavedViewRevisionActions())
	}
	if len(ViewScopes()) != 3 {
		t.Fatalf("scopes = %v", ViewScopes())
	}
	for name, list := range map[string][]string{
		"actions":     toStrings(SavedViewRevisionActions()),
		"scopes":      toStrings(ViewScopes()),
		"node kinds":  toStrings(ViewNodeKinds()),
		"fields":      toStrings(ViewPredicateFields()),
		"relations":   toStrings(ViewGraphRelations()),
		"sort fields": toStrings(ViewSortFields()),
		"group by":    toStrings(ViewGroupFields()),
		"layouts":     toStrings(ViewLayouts()),
		"columns":     toStrings(ViewColumns()),
		"intents":     toStrings(ViewIntentActions()),
		"targets":     toStrings(ViewSubscriptionTargetTypes()),
	} {
		for index := 1; index < len(list); index++ {
			if list[index-1] >= list[index] {
				t.Fatalf("%s vocabulary is not sorted and unique: %v", name, list)
			}
		}
	}
	// Every field admits at least one operator, and every listed operator is a
	// known one: a field with no operator would be a vocabulary entry nothing
	// can ask.
	for _, field := range ViewPredicateFields() {
		operators := ViewFieldOperators(field)
		if len(operators) == 0 {
			t.Fatalf("field %q admits no operator", field)
		}
		for _, operator := range operators {
			if !operator.Valid() {
				t.Fatalf("field %q admits unknown operator %q", field, operator)
			}
		}
	}
}

func ptr(node ViewExpressionV1) *ViewExpressionV1 { return &node }
