package dependency

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// A saved view names the relations its graph predicates traverse, and the
// protocol layer cannot import this package -- the graph layer is built on top
// of the contract, not beside it. So the relation vocabulary exists twice, and
// this is the rule that keeps the two copies one vocabulary.
//
// Drift here would be silent in the worst way: a relation added to the graph but
// missing from the view vocabulary is a question no view can ask, and a relation
// removed from the graph but still in the view vocabulary is a signed filter
// that quietly matches nothing.
func TestSavedViewRelationVocabularyMatchesTheGraph(t *testing.T) {
	graph := Relations()
	view := protocol.ViewGraphRelations()
	if len(graph) != len(view) {
		t.Fatalf("graph has %d relations, saved views know %d", len(graph), len(view))
	}
	for index := range graph {
		if string(graph[index]) != string(view[index]) {
			t.Fatalf("relation %d is %q in the graph and %q in the view vocabulary", index, graph[index], view[index])
		}
	}
	for _, relation := range view {
		if !Relation(relation).Valid() {
			t.Fatalf("saved views can ask about %q, which the graph does not define", relation)
		}
	}
	for _, relation := range graph {
		if !protocol.ViewGraphRelation(relation).Valid() {
			t.Fatalf("the graph defines %q, which no saved view can ask about", relation)
		}
	}
}
