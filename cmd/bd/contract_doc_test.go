package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// The contract document says its command table is generated from the catalog.
// This is what makes that true.
//
// The table drifted instead: `ExitTimeout` was added to 22 rows for
// nostrig-m3x and `ExitIncomplete` to 14 for nostrig-7tm, and the document kept
// its old exit lists both times. A frozen contract whose published exit column
// understates what a command produces is the same defect those beads fixed in
// the catalog -- an operator reads the document, not the Go source, so the
// document is where the claim is made (nostrig-kzp).
//
// The failure prints the row it expected, so correcting the document is a copy
// rather than a hunt.
func TestTheContractTableMatchesTheCatalog(t *testing.T) {
	path := filepath.Join(repoRoot(), "docs", "designs", "bd-compatibility-contract.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document := string(body)
	missing := 0
	for _, spec := range sortedCatalogSpecs() {
		row := contractTableRow(spec)
		if !strings.Contains(document, row) {
			missing++
			t.Errorf("docs/designs/bd-compatibility-contract.md is missing this row:\n%s", row)
		}
	}
	if missing == 0 {
		// Guard the guard: a table that lost its rows entirely would pass a
		// containment check over an empty expectation.
		if strings.Count(document, "| `bd ") < len(bdcompat.Catalog().Specs()) {
			t.Fatalf("the document holds fewer rows than the catalog declares")
		}
	}
}

func sortedCatalogSpecs() []bdcompat.CommandSpec {
	specs := append([]bdcompat.CommandSpec(nil), bdcompat.Catalog().Specs()...)
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name() < specs[j].Name() })
	return specs
}

// contractTableRow renders one row exactly as the document states it.
func contractTableRow(spec bdcompat.CommandSpec) string {
	// The service column names the stable taskfabric operation the command
	// resolves to -- the one fact the catalog actually binds and a contract
	// test resolves against the method registry. Read-only rows have no
	// mutation operation and show none.
	service := "—"
	if operation := strings.TrimSpace(spec.ServiceOperation); operation != "" {
		service = fmt.Sprintf("`%s`", operation)
	}
	outputs := make([]string, 0, len(spec.OutputModes))
	for _, mode := range spec.OutputModes {
		outputs = append(outputs, string(mode))
	}
	exits := make([]string, 0, len(spec.ExitCodes))
	for _, code := range spec.ExitCodes {
		exits = append(exits, fmt.Sprint(code))
	}
	native := spec.NativeAlternative
	if strings.TrimSpace(native) == "" {
		native = "—"
	}
	// A stub's last column is why it refuses and what to use instead, which is
	// its divergence from bd in the only sense a stub has one.
	divergence := spec.Divergence
	if spec.IsStub() {
		divergence = strings.TrimSpace(spec.StubDiagnostic)
		if remediation := strings.TrimSpace(spec.StubRemediation); remediation != "" {
			divergence = strings.TrimSpace(divergence + " — " + remediation)
		}
	}
	return fmt.Sprintf("| `bd %s` | %s | %s | %s | %s | %s | %s |",
		spec.Name(), spec.Disposition, service, native,
		strings.Join(outputs, ", "), strings.Join(exits, ", "), divergence)
}
