package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFormulaValidateCLIJSONAndInvalidReport(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "formula.yaml")
	if err := os.WriteFile(path, []byte(`schema: manifest.formula.v1
formula_id: cli
name: CLI
category: work
variables:
  - name: who
    type: string
    required: true
steps:
  - key: greet
    title: "Hello ${who}"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runFormulaCLI("formula", "validate", path, "--json", "--var", `who="world"`)
	if err != nil {
		t.Fatal(err)
	}
	var envelope formulaValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.formula-validation.v1" || envelope.FormulaID != "cli" || envelope.Revision == "" || len(envelope.Errors) != 0 || envelope.Counts.Steps != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}

	invalid := filepath.Join(root, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{"schema":"manifest.formula.v1","formula_id":"bad","name":"Bad","category":"work","steps":[],"surprise":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err = runFormulaCLI("formula", "validate", invalid, "--json")
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("error=%v code=%d", err, commandErrorExitCode(err))
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "formula_unknown_field" {
		t.Fatalf("invalid envelope=%#v", envelope)
	}
}

func TestFormulaValidateCLIRequiresExplicitStdinFormat(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"formula", "validate", "-", "--json"})
	cmd.SetIn(bytes.NewBufferString(`{"schema":"manifest.formula.v1"}`))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("error=%v code=%d", err, commandErrorExitCode(err))
	}
	var envelope formulaValidationEnvelope
	if decodeErr := json.Unmarshal(output.Bytes(), &envelope); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "formula_decode" {
		t.Fatalf("envelope=%#v", envelope)
	}
}

func runFormulaCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}
