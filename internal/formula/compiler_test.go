package formula

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYAMLAndJSONCompositionCookToSameGoldenProto(t *testing.T) {
	root := filepath.Join("testdata", "equivalent")
	jsonSource, _, err := ReadSource(filepath.Join(root, "root.json"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	yamlSource, _, err := ReadSource(filepath.Join(root, "root.yaml"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	bindings := map[string]json.RawMessage{"name": json.RawMessage(`"world"`)}
	resolver := FileResolver{Root: root}
	jsonProto, err := Cook(context.Background(), jsonSource, bindings, resolver)
	if err != nil {
		t.Fatal(err)
	}
	yamlProto, err := Cook(context.Background(), yamlSource, bindings, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if jsonProto.ProtoDigest != yamlProto.ProtoDigest || jsonProto.FormulaRevision != yamlProto.FormulaRevision {
		t.Fatalf("semantic identities differ:\njson=%s %s\nyaml=%s %s", jsonProto.FormulaRevision, jsonProto.ProtoDigest, yamlProto.FormulaRevision, yamlProto.ProtoDigest)
	}
	const goldenRevision = "d614b57795cac76365cde31708aa86f9751b4f9ed2b8feec7b9e308370bad57f"
	// The digest moved with nostrig-e3l: a cooked proto is still written in the
	// substitution language, so an escaped literal stays escaped in it and is
	// resolved by the pour instead. The revision is unchanged, because the
	// source it is taken over did not change.
	const goldenDigest = "16515479042ca292010fa3d8c7301a2d2d554ef21cdd5bd25be6d52939ff5aaf"
	if jsonProto.FormulaRevision != goldenRevision || jsonProto.ProtoDigest != goldenDigest {
		t.Fatalf("update golden revision=%q digest=%q", jsonProto.FormulaRevision, jsonProto.ProtoDigest)
	}
	if len(jsonProto.Steps) != 2 || jsonProto.Steps[0].Key != "child.prepare" || jsonProto.Steps[0].Title != "Child world" || jsonProto.Steps[1].Title != "$${literal} world" {
		t.Fatalf("steps=%#v", jsonProto.Steps)
	}
	if got := strings.Join(jsonProto.Steps[1].Labels, ","); got != "alpha,beta" {
		t.Fatalf("labels=%q", got)
	}
	if len(jsonProto.Provenance) != 2 || jsonProto.Provenance[0].Alias != "" || jsonProto.Provenance[1].Alias != "child" {
		t.Fatalf("provenance=%#v", jsonProto.Provenance)
	}
	if err := ValidateProto(jsonProto); err != nil {
		t.Fatal(err)
	}
}

func TestCookRetainsRequiredSlotsAndDoesNotRecurse(t *testing.T) {
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"partial","name":"Partial","category":"swarm",
	  "variables":[{"name":"first","type":"string","required":true},{"name":"second","type":"string","required":true}],
	  "steps":[{"key":"one","title":"${first} ${second}"}]
	}`)
	proto, err := Cook(context.Background(), source, map[string]json.RawMessage{"first": json.RawMessage(`"${second}"`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The two halves of the title are different things that used to be spelled
	// the same. The first came from a supplied value and is literal data the
	// contract forbids evaluating again; the second is the slot the pour must
	// still resolve. Cooking now emits them distinguishably, which is what
	// makes non-recursion hold across cook and pour rather than only within one
	// of them (nostrig-e3l).
	if len(proto.Variables) != 1 || proto.Variables[0].Name != "second" || proto.Steps[0].Title != "$${second} ${second}" {
		t.Fatalf("proto=%#v", proto)
	}
	rendered, _, err := renderPourProto(proto, map[string]json.RawMessage{"second": json.RawMessage(`"bound"`)})
	if err != nil {
		t.Fatalf("pour: %v", err)
	}
	if rendered.Steps[0].Title != "${second} bound" {
		t.Fatalf("poured title = %q, want the data left alone and the slot resolved", rendered.Steps[0].Title)
	}
}

func TestDecodeRejectsHostileInputs(t *testing.T) {
	deep := strings.Repeat(`[`, MaxDocumentDepth+2) + `0` + strings.Repeat(`]`, MaxDocumentDepth+2)
	tests := []struct {
		name   string
		format SourceFormat
		body   string
		code   string
	}{
		{"json duplicate", FormatJSON, `{"schema":"a","schema":"b"}`, CodeDecode},
		{"json unknown", FormatJSON, `{"schema":"manifest.formula.v1","unknown":1}`, CodeUnknownField},
		{"json depth", FormatJSON, deep, CodeLimitExceeded},
		{"yaml anchor", FormatYAML, "schema: &schema manifest.formula.v1\ncopy: *schema\n", CodeDecode},
		{"yaml merge", FormatYAML, "base: &base {name: x}\nvalue: {<<: *base}\n", CodeDecode},
		{"yaml float", FormatYAML, "value: 1.5\n", CodeDecode},
		{"yaml timestamp", FormatYAML, "value: 2026-01-01\n", CodeDecode},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := DecodeSource([]byte(test.body), test.format, test.name)
			if err == nil || ErrorCode(err) != test.code {
				t.Fatalf("error=%v code=%s", err, ErrorCode(err))
			}
		})
	}
}

func TestCookRejectsDependencyAndCompositionCycles(t *testing.T) {
	cycle := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"cycle","name":"Cycle","category":"work",
	  "steps":[{"key":"a","title":"A"},{"key":"b","title":"B"}],
	  "dependencies":[{"step":"a","requires":"b"},{"step":"b","requires":"a"}]
	}`)
	if _, err := Cook(context.Background(), cycle, nil, nil); err == nil || ErrorCode(err) != CodeDependencyCycle {
		t.Fatalf("dependency cycle error=%v", err)
	}

	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "a.yaml"), `schema: manifest.formula.v1
formula_id: a
name: A
category: work
steps: [{key: a, title: A}]
components: [{alias: b, path: b.yaml}]
`)
	mustWrite(t, filepath.Join(root, "b.yaml"), `schema: manifest.formula.v1
formula_id: b
name: B
category: work
steps: [{key: b, title: B}]
components: [{alias: a, path: a.yaml}]
`)
	source, _, err := ReadSource(filepath.Join(root, "a.yaml"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Cook(context.Background(), source, nil, FileResolver{Root: root}); err == nil || ErrorCode(err) != CodeCompositionCycle {
		t.Fatalf("composition cycle error=%v", err)
	}
}

func TestResolverRejectsPathEscapeAndArtifactStoreVerifiesDigest(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(parent, "outside.yaml"), `schema: manifest.formula.v1
formula_id: outside
name: Outside
category: work
steps: [{key: outside, title: Outside}]
`)
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"escape","name":"Escape","category":"work",
	  "steps":[{"key":"root","title":"Root"}],
	  "components":[{"alias":"outside","path":"../outside.yaml"}]
	}`)
	source.Origin = filepath.Join(root, "root.json")
	if _, err := Cook(context.Background(), source, nil, FileResolver{Root: root}); err == nil || ErrorCode(err) != CodePathEscape {
		t.Fatalf("path escape error=%v", err)
	}

	plain := mustDecodeJSON(t, `{"schema":"manifest.formula.v1","formula_id":"artifact","name":"Artifact","category":"work","steps":[{"key":"one","title":"One"}]}`)
	proto, err := Cook(context.Background(), plain, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := FileArtifactStore{Root: filepath.Join(root, "protos")}
	path, err := store.Put(proto)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Get(proto.ProtoDigest)
	if err != nil || loaded.ProtoDigest != proto.ProtoDigest {
		t.Fatalf("loaded=%#v err=%v", loaded, err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = []byte(strings.Replace(string(body), `"title": "One"`, `"title": "Changed"`, 1))
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(proto.ProtoDigest); err == nil || ErrorCode(err) != CodeProtoDigest {
		t.Fatalf("tamper error=%v", err)
	}
}

func TestCompilerEnforcesPreflightAndRenderedLimits(t *testing.T) {
	variables := make([]string, 0, 65)
	for index := 0; index < 65; index++ {
		variables = append(variables, `{"name":"v`+string(rune('A'+index%26))+string(rune('a'+index/26))+`","type":"string","required":true}`)
	}
	source := mustDecodeJSON(t, `{"schema":"manifest.formula.v1","formula_id":"large","name":"Large","category":"work","variables":[`+strings.Join(variables, ",")+`],"steps":[{"key":"one","title":"One"}]}`)
	if _, err := Cook(context.Background(), source, nil, nil); err == nil || ErrorCode(err) != CodeLimitExceeded {
		t.Fatalf("variable limit error=%v", err)
	}

	rendered := mustDecodeJSON(t, `{"schema":"manifest.formula.v1","formula_id":"rendered","name":"Rendered","category":"work","variables":[{"name":"value","type":"string","required":true}],"steps":[{"key":"one","title":"${value}"}]}`)
	oversized, _ := json.Marshal(strings.Repeat("x", 16<<10+1))
	if _, err := Cook(context.Background(), rendered, map[string]json.RawMessage{"value": oversized}, nil); err == nil || ErrorCode(err) != CodeLimitExceeded {
		t.Fatalf("rendered limit error=%v", err)
	}

	if _, err := DecodeSource(bytes.Repeat([]byte{'x'}, MaxSourceBytes+1), FormatJSON, "oversized.json"); err == nil || ErrorCode(err) != CodeLimitExceeded {
		t.Fatalf("source limit error=%v", err)
	}
}

func TestCanceledCookReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Cook(ctx, SourceFormula{}, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func mustDecodeJSON(t *testing.T, body string) SourceFormula {
	t.Helper()
	source, err := DecodeSource([]byte(body), FormatJSON, "formula.json")
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
