package bdcompat

import (
	"sort"
	"strings"
	"testing"
)

// requiredSurface is the bd surface the compatibility workstream must
// disposition. A command missing from the catalog would silently become an
// unknown-command usage error, so this list is asserted directly.
var requiredSurface = []string{
	"create", "show", "list", "search", "count", "update", "claim", "close", "reopen",
	"delete", "restore", "purge", "defer", "undefer", "supersede", "pin", "hook",
	"ready",
	"dep add", "dep remove", "dep tree", "dep cycles",
	"comment add", "comment list", "note",
	"history", "diff", "duplicates", "find-duplicates",
	"remember", "memories", "recall", "forget", "prime",
	"cook", "mol pour", "mol show", "mol bond", "mol distill",
	"stale", "orphans", "lint", "doctor", "stats", "preflight",
	"export", "import", "setup", "onboard",
	"dolt", "squash",
}

func TestCatalogCoversRequiredSurface(t *testing.T) {
	catalog := Catalog()
	for _, name := range requiredSurface {
		if _, ok := catalog.Lookup(strings.Split(name, " ")...); !ok {
			t.Errorf("required bd command %q has no disposition", name)
		}
	}
}

func TestCatalogRejectsDuplicateCommandPaths(t *testing.T) {
	spec := CommandSpec{
		Path: []string{"stale"}, Summary: "duplicate", Disposition: DispositionImplement,
		SharedService: "hygiene.Service.Stale", NativeAlternative: "manifest stale",
		OutputModes: []OutputMode{OutputText}, ExitCodes: []int{ExitSuccess}, Item: ItemReads,
	}
	if err := ValidateSpecs([]CommandSpec{spec, spec}); err == nil {
		t.Fatal("expected duplicate command paths to be rejected")
	}
}

func TestCatalogRejectsStubClaimingBackend(t *testing.T) {
	spec := CommandSpec{
		Path: []string{"squash"}, Summary: "stub", Disposition: DispositionStub,
		SharedService: "cliapp.Something", OutputModes: []OutputMode{OutputNone, OutputJSON},
		ExitCodes: []int{ExitNotImplemented}, StubDiagnostic: "d", StubRemediation: "r", Item: ItemContract,
	}
	if err := ValidateSpecs([]CommandSpec{spec}); err == nil {
		t.Fatal("expected a stub claiming a backend to be rejected")
	}
}

func TestCatalogRejectsServedCommandWithoutSuccessExit(t *testing.T) {
	spec := CommandSpec{
		Path: []string{"list"}, Summary: "served", Disposition: DispositionImplement,
		SharedService: "cliapp.TaskReads.List", NativeAlternative: "manifest task list",
		OutputModes: []OutputMode{OutputText}, ExitCodes: []int{ExitIncomplete}, Item: ItemReads,
	}
	if err := ValidateSpecs([]CommandSpec{spec}); err == nil {
		t.Fatal("expected a served command without exit 0 to be rejected")
	}
}

func TestCatalogRejectsServedCommandClaimingNotImplemented(t *testing.T) {
	spec := CommandSpec{
		Path: []string{"list"}, Summary: "served", Disposition: DispositionImplement,
		SharedService: "cliapp.TaskReads.List", NativeAlternative: "manifest task list",
		OutputModes: []OutputMode{OutputText}, ExitCodes: []int{ExitSuccess, ExitNotImplemented}, Item: ItemReads,
	}
	if err := ValidateSpecs([]CommandSpec{spec}); err == nil {
		t.Fatal("expected a served command declaring exit 9 to be rejected")
	}
}

func TestStubsAreDeterministicAndLandWithTheContractItem(t *testing.T) {
	for _, spec := range Catalog().Stubs() {
		if spec.Item != ItemContract {
			t.Errorf("stub %q must land with the contract item, got %d", spec.Name(), spec.Item)
		}
		if len(spec.ExitCodes) != 1 || spec.ExitCodes[0] != ExitNotImplemented {
			t.Errorf("stub %q must declare exactly exit %d, got %v", spec.Name(), ExitNotImplemented, spec.ExitCodes)
		}
		if spec.OutputModes[0] != OutputNone {
			t.Errorf("stub %q must not write stdout", spec.Name())
		}
		if !strings.Contains(spec.StubDiagnostic, spec.Name()) {
			t.Errorf("stub %q diagnostic must name the command, got %q", spec.Name(), spec.StubDiagnostic)
		}
		if strings.TrimSpace(spec.StubRemediation) == "" {
			t.Errorf("stub %q must carry a remediation", spec.Name())
		}
	}
}

func TestDoltIsNotApplicableRatherThanUnimplementedDatabase(t *testing.T) {
	spec, ok := Catalog().Lookup("dolt")
	if !ok {
		t.Fatal("dolt must be cataloged")
	}
	if !strings.Contains(spec.StubDiagnostic, "N/A") {
		t.Errorf("dolt must be reported as N/A, got %q", spec.StubDiagnostic)
	}
	if !strings.Contains(spec.StubDiagnostic, "Nostr") {
		t.Errorf("dolt diagnostic must explain that Manifest is not Dolt, got %q", spec.StubDiagnostic)
	}
}

func TestBondAndDistillAreStubsNotInventedComposition(t *testing.T) {
	for _, name := range []string{"mol bond", "mol distill"} {
		spec, ok := Catalog().Lookup(strings.Split(name, " ")...)
		if !ok {
			t.Fatalf("%s must be cataloged", name)
		}
		if spec.Disposition != DispositionStub {
			t.Errorf("%s must be a stub while no backend exists, got %q", name, spec.Disposition)
		}
	}
}

func TestServedCommandsNameSharedServiceAndNativeAlternative(t *testing.T) {
	for _, spec := range Catalog().Specs() {
		if spec.IsStub() {
			continue
		}
		if strings.TrimSpace(spec.SharedService) == "" {
			t.Errorf("command %q must name the shared service that performs the work", spec.Name())
		}
		if strings.TrimSpace(spec.NativeAlternative) == "" {
			t.Errorf("command %q must name a native Manifest alternative", spec.Name())
		}
		if spec.Item == ItemContract {
			t.Errorf("command %q is served and cannot land in the contract item", spec.Name())
		}
	}
}

func TestMutationOperationsAreSortedAndDeduplicated(t *testing.T) {
	operations := Catalog().MutationOperations()
	if len(operations) == 0 {
		t.Fatal("expected mutation operations in the catalog")
	}
	if !sort.StringsAreSorted(operations) {
		t.Errorf("mutation operations must be sorted, got %v", operations)
	}
	seen := make(map[string]struct{}, len(operations))
	for _, operation := range operations {
		if _, duplicate := seen[operation]; duplicate {
			t.Errorf("duplicate mutation operation %q", operation)
		}
		seen[operation] = struct{}{}
	}
	if _, ok := seen["task-claim"]; !ok {
		t.Error("claim must resolve through the coordinated task-claim operation")
	}
}

// Every coordinated command can time out, and the frozen surface has to say so.
//
// The catalog declared the timeout outcome on two rows out of twenty-four. It
// was not that the other twenty-two could not time out: `bd create` against a
// coordinator that is restarting exits 5, which the live restart scenario now
// proves, and it did so while its own row admitted only success. The omission
// was systematic, exactly as the ExitIncomplete omission was, so the rule is
// asserted over the catalog rather than kept as a list someone must remember to
// extend.
func TestEveryCoordinatedCommandListsExitTimeout(t *testing.T) {
	coordinated := 0
	for _, spec := range Catalog().Specs() {
		if strings.TrimSpace(spec.ServiceOperation) == "" {
			continue
		}
		coordinated++
		listed := false
		for _, code := range spec.ExitCodes {
			if code == ExitTimeout {
				listed = true
			}
		}
		if !listed {
			t.Errorf("%s waits for a coordinator response but its row does not admit exit %d: %v",
				spec.Name(), ExitTimeout, spec.ExitCodes)
		}
	}
	if coordinated == 0 {
		t.Fatal("no catalog row names a service operation; the rule would assert nothing")
	}
}
