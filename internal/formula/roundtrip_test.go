package formula

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// A cooked proto must be pourable. Both halves of the pipeline are the point:
// cooking that produces an artifact no surface can instantiate has produced
// nothing.
//
// The shared `equivalent` fixture is the case that exposed this
// (nostrig-e3l, found while proving nostrig-03q): it escapes a literal with
// `$${literal}`, cook resolved that escape into the artifact, and the pour then
// read the result as a reference to a variable no formula declares and refused
// with substitution_invalid. Every surface was affected, native and
// compatibility alike, because both pour the same artifact.
func TestTheSharedFixtureCooksToAProtoThatPours(t *testing.T) {
	root := filepath.Join("testdata", "equivalent")
	source, _, err := ReadSource(filepath.Join(root, "root.yaml"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	proto, err := Cook(context.Background(), source, nil, FileResolver{Root: root})
	if err != nil {
		t.Fatalf("cook: %v", err)
	}
	// Cooked with no bindings at all, the required variable is still a slot and
	// the escaped literal is still escaped: the artifact is text plus slots.
	if len(proto.Variables) != 1 || proto.Variables[0].Name != "name" {
		t.Fatalf("proto variables = %#v, want the unbound slot", proto.Variables)
	}
	plan, err := Instantiate(PourRequest{
		Repository: "30617:owner:repo", Proto: proto,
		Bindings:    map[string]json.RawMessage{"name": json.RawMessage(`"world"`)},
		InstanceKey: "equivalent-1", Mode: protocol.MoleculeModePersistent, AtUnix: 1_700_000_000,
	})
	if err != nil {
		t.Fatalf("pour: %v", err)
	}
	titles := make([]string, 0, len(plan.Children))
	for _, child := range plan.Children {
		titles = append(titles, child.Title)
	}
	// `$${literal}` is a literal `${literal}`, and `${name}` is the slot the
	// pour resolved. One instance of each, spelled the same way in the source
	// they came from, is what the escape exists to distinguish.
	want := []string{"Child world", "${literal} world"}
	if strings.Join(titles, "|") != strings.Join(want, "|") {
		t.Fatalf("poured titles = %q, want %q", titles, want)
	}
}

// The escape survives any number of cooks. A proto is a reusable artifact: it
// can be cooked from a formula, poured, and cooked again from the same source
// with more bindings, and the literal must not drift toward becoming a
// reference at any point.
func TestEscapedLiteralsSurviveRepeatedRendering(t *testing.T) {
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"escapes","name":"Escapes","category":"work",
	  "variables":[{"name":"first","type":"string","required":false,"default":"one"},{"name":"second","type":"string","required":true}],
	  "steps":[{"key":"only","title":"$${literal} ${first} ${second}","labels":["$${tag}"]}]
	}`)
	partial, err := Cook(context.Background(), source, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if partial.Steps[0].Title != "$${literal} one ${second}" {
		t.Fatalf("cooked title = %q", partial.Steps[0].Title)
	}
	if len(partial.Steps[0].Labels) != 1 || partial.Steps[0].Labels[0] != "$${tag}" {
		t.Fatalf("cooked labels = %q", partial.Steps[0].Labels)
	}
	rendered, _, err := renderPourProto(partial, map[string]json.RawMessage{"second": json.RawMessage(`"two"`)})
	if err != nil {
		t.Fatalf("pour: %v", err)
	}
	if rendered.Steps[0].Title != "${literal} one two" {
		t.Fatalf("poured title = %q, want the literal resolved exactly once", rendered.Steps[0].Title)
	}
	if rendered.Steps[0].Labels[0] != "${tag}" {
		t.Fatalf("poured labels = %q", rendered.Steps[0].Labels)
	}
}

// A supplied value that looks like a reference is data, in both passes. This is
// the contract's non-recursion rule stated across the two renders a molecule
// has rather than within one of them.
func TestSuppliedValuesThatLookLikeReferencesStayData(t *testing.T) {
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"data","name":"Data","category":"work",
	  "variables":[{"name":"first","type":"string","required":true},{"name":"second","type":"string","required":true}],
	  "steps":[{"key":"only","title":"${first}","labels":["${first}"]}]
	}`)
	proto, err := Cook(context.Background(), source, map[string]json.RawMessage{"first": json.RawMessage(`"${second}"`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rendered, _, err := renderPourProto(proto, map[string]json.RawMessage{"second": json.RawMessage(`"resolved"`)})
	if err != nil {
		t.Fatalf("pour: %v", err)
	}
	if rendered.Steps[0].Title != "${second}" || rendered.Steps[0].Labels[0] != "${second}" {
		t.Fatalf("poured step = %#v, want the supplied bytes verbatim", rendered.Steps[0])
	}
}

// A string-list expansion is data too: a list element bound at cook time must
// not become a reference the pour resolves.
func TestExpandedListValuesStayData(t *testing.T) {
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"lists","name":"Lists","category":"work",
	  "variables":[{"name":"tags","type":"string-list","required":true},{"name":"kept","type":"string","required":true}],
	  "steps":[{"key":"only","title":"${kept}","labels":["${tags}"]}]
	}`)
	proto, err := Cook(context.Background(), source, map[string]json.RawMessage{"tags": json.RawMessage(`["${kept}","plain"]`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rendered, _, err := renderPourProto(proto, map[string]json.RawMessage{"kept": json.RawMessage(`"resolved"`)})
	if err != nil {
		t.Fatalf("pour: %v", err)
	}
	if strings.Join(rendered.Steps[0].Labels, "|") != "${kept}|plain" {
		t.Fatalf("poured labels = %q, want the expanded values verbatim", rendered.Steps[0].Labels)
	}
	if rendered.Steps[0].Title != "resolved" {
		t.Fatalf("poured title = %q, want the slot resolved", rendered.Steps[0].Title)
	}
}
