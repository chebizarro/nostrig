package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	corpus "github.com/chebizarro/nostrig/test/compat/beads"
	"github.com/spf13/cobra"
)

// This file is the catalog-derived gate over the workflow corpus.
//
// The frozen disposition catalog is the contract, so coverage is measured
// against it rather than against a second hand-maintained command list. A row
// added to the catalog without a scenario fails here, and a scenario that
// claims to cover a command it does not actually invoke fails here too.

// TestBDCompatibilityCatalogCoverage is the coverage gate.
func TestBDCompatibilityCatalogCoverage(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	catalog := bdcompat.Catalog()
	covered := map[string]bool{}

	for _, scenario := range scenarios {
		for _, step := range scenario.Steps {
			if step.Control != nil {
				// A control step drives the backend instead of running a
				// command, so it has no argv to resolve and claims no
				// command coverage.
				continue
			}
			where := scenario.Name + "/" + step.ID
			resolved, err := resolveStepCommand(step.Argv)
			if err != nil {
				t.Errorf("%s: %v", where, err)
				continue
			}
			for _, declaration := range step.Coverage {
				spec, known := catalog.Lookup(strings.Fields(declaration.Command)...)
				if !known {
					t.Errorf("%s declares coverage of %q, which is not a catalog row", where, declaration.Command)
					continue
				}
				// A step proves things about the command it ran. Letting a
				// step claim a command it never invoked would make the
				// coverage report fiction.
				if declaration.Command != resolved {
					t.Errorf("%s runs %q but declares coverage of %q", where, resolved, declaration.Command)
					continue
				}
				if err := checkDispositionAgreement(spec, step, declaration); err != nil {
					t.Errorf("%s: %v", where, err)
				}
				covered[declaration.Command] = true
			}
		}
	}

	if missing := uncoveredServedCommands(catalog.Specs(), covered); len(missing) != 0 {
		t.Errorf("these served catalog rows have no scenario coverage: %v", missing)
	}
}

// uncoveredServedCommands is the gate itself, separated from the corpus so it
// can be exercised against a hypothetical catalog.
//
// Only served rows are required to appear: a stub proves its contract through
// the generated stub matrix rather than through a workflow.
func uncoveredServedCommands(specs []bdcompat.CommandSpec, covered map[string]bool) []string {
	missing := make([]string, 0)
	for _, spec := range specs {
		if spec.IsStub() || covered[spec.Name()] {
			continue
		}
		missing = append(missing, spec.Name())
	}
	sort.Strings(missing)
	return missing
}

// resolveStepCommand resolves a step's argv through the real Cobra tree and
// returns the catalog key of the leaf it lands on.
func resolveStepCommand(argv []string) (string, error) {
	root, _ := newRootCmd()
	command, _, err := root.Find(argv)
	if err != nil {
		return "", err
	}
	if command == root {
		return "", &resolutionError{argv: argv, reason: "resolves to the root command"}
	}
	// A group such as `dep` is not a contract row; only leaves are.
	if len(command.Commands()) != 0 {
		return "", &resolutionError{argv: argv, reason: "resolves to command group " + command.Name()}
	}
	return commandPathOf(command), nil
}

type resolutionError struct {
	argv   []string
	reason string
}

func (e *resolutionError) Error() string {
	return "argv " + strings.Join(e.argv, " ") + " " + e.reason
}

// checkDispositionAgreement rejects a declaration that contradicts the row it
// claims to cover.
func checkDispositionAgreement(spec bdcompat.CommandSpec, step corpus.Step, declaration corpus.CoverageDeclaration) error {
	modes := map[bdcompat.OutputMode]bool{}
	for _, mode := range spec.OutputModes {
		modes[mode] = true
	}
	for _, assertion := range declaration.Asserts {
		switch assertion {
		case corpus.AssertJSONEnvelope:
			if !modes[bdcompat.OutputJSON] {
				return &dispositionError{spec.Name(), "asserts a JSON envelope but the row has no json output mode"}
			}
		case corpus.AssertStdout:
			// A row whose only mode is none never writes stdout, so a stdout
			// assertion against it could only ever assert emptiness, which the
			// exit and stderr assertions already cover.
			if !modes[bdcompat.OutputText] && !modes[bdcompat.OutputJSON] && !modes[bdcompat.OutputJSONL] {
				return &dispositionError{spec.Name(), "asserts stdout but the row never writes stdout"}
			}
			if step.Stdout.Empty {
				return &dispositionError{spec.Name(), "asserts stdout but the step pins stdout empty"}
			}
		case corpus.AssertStderr:
			if step.Stderr.Empty {
				return &dispositionError{spec.Name(), "asserts stderr but the step pins stderr empty"}
			}
		}
	}
	if !cataloguedExit(spec, step.ExpectedExit) {
		return &dispositionError{spec.Name(),
			"expects an exit code the catalog does not list for it: " + strconv.Itoa(step.ExpectedExit)}
	}
	return nil
}

// exitDiscrepancy is one place the shipped behavior and the frozen catalog
// disagree about an exit code.
//
// Each entry is a filed product gap, not a tolerance: the corpus pins the
// current behavior so the gap is visible and its fix is a visible diff. New
// disagreements are not admitted, and an entry that stops occurring fails
// TestQuarantinedExitDiscrepanciesAreStillReal, so this list cannot outlive
// the bugs it describes.
type exitDiscrepancy struct {
	command string
	exit    int
	bead    string
}

// knownExitDiscrepancies quarantines observed exit codes the catalog does not
// admit. It is empty: every entry it held has been fixed rather than tolerated.
//
// It is deliberately retained as a mechanism. A new disagreement must be filed
// and listed here rather than silently widening a catalog row, and
// TestQuarantinedExitDiscrepanciesAreStillReal deletes entries that stop
// occurring so a quarantine cannot outlive its bug.
var knownExitDiscrepancies = []exitDiscrepancy{}

func quarantinedExit(command string, exit int) bool {
	for _, known := range knownExitDiscrepancies {
		if known.command == command && known.exit == exit {
			return true
		}
	}
	return false
}

// cataloguedExit reports whether the catalog admits this outcome.
//
// ExitUsage is admitted for every command: a wrong argument is rejected by the
// shell before the row's own behavior is reached, so it is not a property of
// the row.
func cataloguedExit(spec bdcompat.CommandSpec, exit int) bool {
	if exit == bdcompat.ExitUsage || quarantinedExit(spec.Name(), exit) {
		return true
	}
	for _, code := range spec.ExitCodes {
		if code == exit {
			return true
		}
	}
	return false
}

// A quarantine entry that no scenario still triggers has outlived its bug, and
// leaving it in place would let a future regression slip through the gate.
func TestQuarantinedExitDiscrepanciesAreStillReal(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	observed := map[string]bool{}
	catalog := bdcompat.Catalog()
	for _, scenario := range scenarios {
		for _, step := range scenario.Steps {
			for _, declaration := range step.Coverage {
				spec, ok := catalog.Lookup(strings.Fields(declaration.Command)...)
				if !ok {
					continue
				}
				if !slicesContainInt(spec.ExitCodes, step.ExpectedExit) && step.ExpectedExit != bdcompat.ExitUsage {
					observed[declaration.Command+":"+strconv.Itoa(step.ExpectedExit)] = true
				}
			}
		}
	}
	for _, known := range knownExitDiscrepancies {
		key := known.command + ":" + strconv.Itoa(known.exit)
		if !observed[key] {
			t.Errorf("quarantine entry %s (%s) no longer occurs; delete it and close the bead", key, known.bead)
		}
		if !strings.HasPrefix(known.bead, "nostrig-") {
			t.Errorf("quarantine entry %s must name the bead tracking it", key)
		}
		delete(observed, key)
	}
	if len(observed) != 0 {
		t.Errorf("these exit-code discrepancies are unquarantined and unfiled: %v", observed)
	}
}

// A mutation that names an existing task must resolve its current revision, and
// refuses with ExitIncomplete rather than signing against unproven evidence.
// The catalog rows for those commands must say so.
//
// The catalog previously omitted it everywhere, which was quarantined for claim
// alone; the omission was systematic across every revision-resolving row. This
// asserts the rule against real behavior rather than a hand-maintained list: it
// runs each mutation against an index with no proven coverage and requires the
// row to admit whatever actually happens.
func TestEveryRevisionResolvingMutationListsExitIncomplete(t *testing.T) {
	// Each mutation, with the arguments that get it past argument validation to
	// the point where it must resolve task-alpha's revision.
	revisionResolving := [][]string{
		{"claim", "task-alpha"},
		{"close", "task-alpha"},
		{"update", "task-alpha", "--title", "renamed"},
		{"comment", "add", "task-alpha", "a comment"},
		{"note", "task-alpha", "a note"},
		{"defer", "task-alpha", "--until", "2030-01-01T00:00:00Z"},
		{"undefer", "task-alpha"},
		{"reopen", "task-alpha"},
		{"delete", "task-alpha"},
		{"restore", "task-alpha"},
		{"purge", "task-alpha"},
		{"pin", "task-alpha"},
		{"hook", "task-alpha"},
		{"supersede", "task-alpha", "--with", "task-beta"},
	}
	catalog := bdcompat.Catalog()
	for _, args := range revisionResolving {
		name := strings.Join(args[:1], " ")
		if args[0] == "comment" {
			name = "comment add"
		}
		t.Run(name, func(t *testing.T) {
			index := seedIndex(t, false) // no proven coverage
			result := index.run(t, append([]string{
				"--json", "--dry-run", "--recipient", bdTestRecipient}, args...)...)

			if result.exit != bdcompat.ExitIncomplete {
				t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
			}
			if !strings.Contains(result.stderr, "revision_evidence_incomplete") {
				t.Errorf("stderr = %q, want the revision_evidence_incomplete code", result.stderr)
			}
			spec, ok := catalog.Lookup(strings.Fields(name)...)
			if !ok {
				t.Fatalf("no catalog row for %q", name)
			}
			if !slicesContainInt(spec.ExitCodes, bdcompat.ExitIncomplete) {
				t.Errorf("catalog row %q omits ExitIncomplete but the command exits %d",
					name, bdcompat.ExitIncomplete)
			}
		})
	}

	// The contrast: a mutation that resolves no base revision has no revision
	// evidence to be incomplete, so it never exits this way for that reason.
	// It can still exit 7 for the other one, which the rule below covers.
	for _, args := range [][]string{{"create", "a title"}} {
		index := seedIndex(t, false)
		result := index.run(t, append([]string{
			"--json", "--dry-run", "--recipient", bdTestRecipient}, args...)...)
		if strings.Contains(result.stderr, "revision_evidence_incomplete") {
			t.Errorf("%v resolved a base revision: %q", args, result.stderr)
		}
	}
}

// Every command that reaches a coordinator can end without an answer.
//
// A coordinated command is published to relays and waits for an authoritative
// response. When no relay proves the exchange -- every one unreachable, or every
// stream dead before it acknowledged anything -- nothing was established,
// including whether the coordinator ever saw the command. That is exit 7, the
// same answer an unproven read gives, and every row that can produce it must
// say so.
//
// The rule is asserted over the whole catalog rather than for the three rows
// that were missing it, because that is how the same omission was found to be
// systematic twice before (nostrig-7tm, nostrig-m3x): a row-by-row fix leaves
// the next row to be discovered by an operator.
func TestEveryCoordinatedRowListsExitIncomplete(t *testing.T) {
	for _, spec := range bdcompat.Catalog().Specs() {
		if strings.TrimSpace(spec.ServiceOperation) == "" {
			continue
		}
		if !slicesContainInt(spec.ExitCodes, bdcompat.ExitIncomplete) {
			t.Errorf("catalog row %q reaches a coordinator over relays but omits ExitIncomplete, which a relay outage produces",
				spec.Name())
		}
	}
}

// The behavioral half: an outage during a coordinated mutation is classified as
// incomplete rather than as an internal fault of this process.
func TestARelayOutageDuringACoordinatedMutationIsIncomplete(t *testing.T) {
	unreachable := &nip34.RelayUnreachableError{
		Relays: []string{"wss://relay.invalid"},
		Failures: []*nip34.RelayQueryFailure{{
			Relay: "wss://relay.invalid", Stage: nip34.RelayStageConnect,
			Cause: errors.New("dial tcp: connection refused"),
		}},
	}
	if kind := cliapp.Classify(unreachable); kind != cliapp.ErrorIncomplete {
		t.Fatalf("Classify = %q, want %q", kind, cliapp.ErrorIncomplete)
	}
	if code := bdcompat.ExitCode(bdcompat.WithCommand("create", unreachable)); code != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d", code, bdcompat.ExitIncomplete)
	}
}

func slicesContainInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type dispositionError struct {
	command string
	reason  string
}

func (e *dispositionError) Error() string { return e.command + " " + e.reason }

// The acceptance criterion: a catalog row with no scenario coverage must fail
// the gate. Adding a real row is the thing this gate exists to catch, so it is
// proved against a synthetic one rather than by waiting for a regression.
func TestCoverageGateFailsForAnUncoveredCatalogRow(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	covered := map[string]bool{}
	for _, scenario := range scenarios {
		for _, command := range scenario.CoveredCommands() {
			covered[command] = true
		}
	}
	specs := bdcompat.Catalog().Specs()
	if missing := uncoveredServedCommands(specs, covered); len(missing) != 0 {
		t.Fatalf("the committed corpus must already be complete, missing: %v", missing)
	}

	synthetic := append(append([]bdcompat.CommandSpec(nil), specs...), bdcompat.CommandSpec{
		Path: []string{"triage"}, Summary: "A hypothetical new bd command",
		Disposition:       bdcompat.DispositionImplement,
		NativeAlternative: "manifest triage",
		OutputModes:       []bdcompat.OutputMode{bdcompat.OutputText},
	})
	missing := uncoveredServedCommands(synthetic, covered)
	if len(missing) != 1 || missing[0] != "triage" {
		t.Fatalf("a new served row must be reported as uncovered, got %v", missing)
	}
}

// TestCatalogCoverageSummary emits a compact record of what the corpus covers.
//
// It asserts nothing the coverage gate does not already assert; it exists so a
// CI run retains a readable artifact of the coverage it achieved, rather than
// only the fact that a gate passed.
func TestCatalogCoverageSummary(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	covered := map[string][]string{}
	steps, tiers := 0, map[corpus.Tier]int{}
	for _, scenario := range scenarios {
		tiers[scenario.Tier]++
		steps += len(scenario.Steps)
		for _, command := range scenario.CoveredCommands() {
			covered[command] = append(covered[command], scenario.Name)
		}
	}

	specs := bdcompat.Catalog().Specs()
	served, stubs := 0, 0
	for _, spec := range specs {
		if spec.IsStub() {
			stubs++
			continue
		}
		served++
	}
	t.Logf("catalog rows=%d served=%d stubs=%d", len(specs), served, stubs)
	t.Logf("scenarios=%d steps=%d hermetic=%d process=%d live=%d",
		len(scenarios), steps, tiers[corpus.TierHermetic], tiers[corpus.TierProcess], tiers[corpus.TierLive])
	t.Logf("commands covered=%d uncovered=%v", len(covered), uncoveredServedCommands(specs, boolKeys(covered)))

	names := make([]string, 0, len(covered))
	for command := range covered {
		names = append(names, command)
	}
	sort.Strings(names)
	for _, command := range names {
		scenarioNames := append([]string(nil), covered[command]...)
		sort.Strings(scenarioNames)
		t.Logf("  %-18s %s", command, strings.Join(scenarioNames, ","))
	}
}

func boolKeys(values map[string][]string) map[string]bool {
	keys := make(map[string]bool, len(values))
	for key := range values {
		keys[key] = true
	}
	return keys
}

// Every stub is generated from the catalog rather than from a second list, so a
// new stub is certified the moment it is cataloged.
//
// The workspace is deliberately poisoned: an unparseable Manifest marker, an
// invalid repository address, and a Beads projection sentinel. A stub must fail
// with its own not-implemented diagnostic here, because a configuration error
// instead would mean it read configuration it has no business reading.
func TestEveryCatalogedStubFailsIdenticallyFromAPoisonedWorkspace(t *testing.T) {
	restoreEnvironment := isolateEnvironment(t)
	defer restoreEnvironment()

	root := poisonedWorkspace(t)
	sentinel := filepath.Join(root, ".beads", "issues.jsonl")
	before := readFileBytes(t, sentinel)
	marker := filepath.Join(root, ".manifest", "workspace.json")
	markerBefore := readFileBytes(t, marker)

	poison := map[string]string{
		"MANIFEST_REPO_ADDR": "not-a-repository-coordinate",
		"MANIFEST_INDEX_DB":  filepath.Join(root, "does-not-exist.db"),
		"NOSTR_RELAY":        "not-a-relay-url",
	}

	stubs := bdcompat.Catalog().Stubs()
	if len(stubs) == 0 {
		t.Fatal("the catalog lists no stubs")
	}
	for _, spec := range stubs {
		t.Run(spec.Name(), func(t *testing.T) {
			for _, form := range []struct {
				name string
				argv []string
			}{
				{"text", spec.Path},
				{"json", append([]string{"--json"}, spec.Path...)},
			} {
				capture, err := corpusExecutor{}.Execute(context.Background(), corpus.Invocation{
					StepID: spec.Name() + "-" + form.name, Argv: form.argv, Dir: root, Env: poison,
				})
				if err != nil {
					t.Fatalf("%s form: %v", form.name, err)
				}
				if capture.ExitCode != bdcompat.ExitNotImplemented {
					t.Fatalf("%s form exit = %d, want %d (stderr %q)",
						form.name, capture.ExitCode, bdcompat.ExitNotImplemented, capture.Stderr)
				}
				if len(capture.Stdout) != 0 {
					t.Errorf("%s form wrote stdout: %q", form.name, capture.Stdout)
				}
				if !strings.Contains(string(capture.Stderr), spec.StubDiagnostic) {
					t.Errorf("%s form is missing the catalog diagnostic %q, got %q",
						form.name, spec.StubDiagnostic, capture.Stderr)
				}
				if !strings.Contains(string(capture.Stderr), spec.StubRemediation) {
					t.Errorf("%s form is missing the catalog remediation %q, got %q",
						form.name, spec.StubRemediation, capture.Stderr)
				}
				if form.name != "json" {
					continue
				}
				var envelope bdcompat.ErrorEnvelope
				if err := json.Unmarshal(capture.Stderr, &envelope); err != nil {
					t.Fatalf("json form stderr must be one error envelope: %v (%q)", err, capture.Stderr)
				}
				if envelope.Schema != bdcompat.ErrorSchema {
					t.Errorf("schema = %q, want %q", envelope.Schema, bdcompat.ErrorSchema)
				}
				if envelope.Command != spec.Name() {
					t.Errorf("command = %q, want %q", envelope.Command, spec.Name())
				}
				if envelope.Error.Code != "not_implemented" {
					t.Errorf("code = %q, want not_implemented", envelope.Error.Code)
				}
			}
		})
	}

	if after := readFileBytes(t, sentinel); string(after) != string(before) {
		t.Error("a stub must never touch the Beads compatibility projection")
	}
	if after := readFileBytes(t, marker); string(after) != string(markerBefore) {
		t.Error("a stub must never rewrite the workspace marker")
	}
}

// Every scenario step must resolve to a registered leaf command; an argv that
// no longer resolves means the corpus is describing a command tree that does
// not exist.
func TestEveryScenarioStepResolvesToARegisteredLeaf(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	registered := registeredCommandPaths(t)
	for _, scenario := range scenarios {
		for _, step := range scenario.Steps {
			if step.Control != nil {
				continue
			}
			resolved, err := resolveStepCommand(step.Argv)
			if err != nil {
				t.Errorf("%s/%s: %v", scenario.Name, step.ID, err)
				continue
			}
			if !registered[resolved] {
				t.Errorf("%s/%s resolves to %q, which is not registered", scenario.Name, step.ID, resolved)
			}
		}
	}
}

// A coverage declaration naming a command group would credit the whole family
// for one leaf's behavior.
func TestCoverageDeclarationsNameLeavesOnly(t *testing.T) {
	scenarios, err := corpus.LoadCorpus(corpusRoot())
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	groups := map[string]bool{}
	root, _ := newRootCmd()
	var walk func(*cobra.Command)
	walk = func(command *cobra.Command) {
		for _, child := range command.Commands() {
			if len(child.Commands()) != 0 {
				groups[commandPathOf(child)] = true
			}
			walk(child)
		}
	}
	walk(root)

	for _, scenario := range scenarios {
		for _, command := range scenario.CoveredCommands() {
			if groups[command] {
				t.Errorf("%s declares coverage of the command group %q", scenario.Name, command)
			}
		}
	}
}

// poisonedWorkspace builds the hostile workspace the stub matrix runs from.
func poisonedWorkspace(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".manifest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".manifest", "workspace.json"),
		[]byte("{not json at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".beads", "issues.jsonl"),
		[]byte(`{"id":"bd-sentinel","title":"never imported"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}
