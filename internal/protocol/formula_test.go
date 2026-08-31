package protocol_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestFormulaCanonicalRevisionAndEntityValidation(t *testing.T) {
	first := protocol.FormulaV1{
		Schema: protocol.SchemaFormulaV1, FormulaID: "release", Name: "Release", Category: protocol.FormulaCategoryWork,
		Variables: []protocol.FormulaVariableV1{
			{Name: "zone", Type: protocol.FormulaVariableString, Required: true},
			{Name: "count", Type: protocol.FormulaVariableInteger, Default: json.RawMessage(`2`)},
		},
		Steps:        []protocol.FormulaStepV1{{Key: "verify", Title: "Verify ${zone}"}, {Key: "build", Title: "Build ${count}"}},
		Dependencies: []protocol.FormulaDependencyV1{{Step: "verify", Requires: "build"}},
	}
	second := first
	second.Variables = []protocol.FormulaVariableV1{first.Variables[1], first.Variables[0]}
	second.Steps = []protocol.FormulaStepV1{first.Steps[1], first.Steps[0]}

	canonicalFirst, err := protocol.CanonicalFormulaV1(first, "")
	if err != nil {
		t.Fatal(err)
	}
	canonicalSecond, err := protocol.CanonicalFormulaV1(second, "")
	if err != nil {
		t.Fatal(err)
	}
	if canonicalFirst.Revision != canonicalSecond.Revision || len(canonicalFirst.Revision) != 64 {
		t.Fatalf("revisions differ: %s %s", canonicalFirst.Revision, canonicalSecond.Revision)
	}
	if canonicalFirst.Dependencies[0].Relation != "blocks" || canonicalFirst.Variables[0].Name != "count" || canonicalFirst.Steps[0].Key != "build" {
		t.Fatalf("formula was not normalized: %#v", canonicalFirst)
	}

	repository := "30617:" + strings.Repeat("a", 64) + ":repo"
	entity, err := protocol.BuildFormulaEntity(canonicalFirst, repository)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestCollaborationEntityEvent(entity, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := protocol.ValidateCollaborationEntityEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	formula, err := protocol.DecodeFormula(*decoded)
	if err != nil {
		t.Fatal(err)
	}
	if formula.Revision != canonicalFirst.Revision || formula.FormulaID != "release" {
		t.Fatalf("decoded formula=%#v", formula)
	}
}

func TestFormulaRejectsRevisionMismatchAndCredentials(t *testing.T) {
	formula := protocol.FormulaV1{
		Schema: protocol.SchemaFormulaV1, FormulaID: "secure", Revision: strings.Repeat("0", 64), Name: "Secure", Category: protocol.FormulaCategoryWork,
		Steps: []protocol.FormulaStepV1{{Key: "run", Title: "Run"}},
	}
	if _, err := protocol.CanonicalFormulaV1(formula, ""); err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("revision error=%v", err)
	}
	formula.Revision = ""
	formula.Dependencies = []protocol.FormulaDependencyV1{{Step: "run", Requires: "run", Gate: &protocol.FormulaGateV1{
		Key: "ci", Mode: protocol.FormulaGateCI, Configuration: map[string]json.RawMessage{"nested": json.RawMessage(`{"token":"nope"}`)},
	}}}
	if _, err := protocol.CanonicalFormulaV1(formula, ""); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("credential error=%v", err)
	}
}
