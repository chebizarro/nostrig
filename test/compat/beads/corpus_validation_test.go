package beads

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests validate the committed corpus without executing bd.
//
// They exist so a malformed manifest, a missing input, an orphaned golden, or a
// committed secret fails fast in a package that has no dependency on the
// command tree. The behavioral gate lives in cmd/bd, where newRootCmd is
// reachable; everything provable from the files alone is proved here.

func loadCommittedCorpus(t *testing.T) []Scenario {
	t.Helper()
	scenarios, err := LoadCorpus(".")
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	if len(scenarios) == 0 {
		t.Fatal("the committed corpus is empty")
	}
	return scenarios
}

func TestCommittedManifestsAreValid(t *testing.T) {
	scenarios := loadCommittedCorpus(t)
	for _, scenario := range scenarios {
		if err := scenario.Validate(); err != nil {
			t.Errorf("%s: %v", scenario.SourcePath, err)
		}
		if len(scenario.Steps) == 0 {
			t.Errorf("%s declares no steps", scenario.Name)
		}
		for _, criterion := range scenario.Criteria {
			// A criterion is what the scenario is for. A bare command name
			// would let the corpus grow without anyone stating what it proves.
			if len(strings.Fields(criterion)) < 5 {
				t.Errorf("%s: criterion %q does not state what the scenario proves", scenario.Name, criterion)
			}
		}
	}
}

// A golden belongs to exactly one step. Sharing one would make a failure
// ambiguous and let a refresh of one step silently rewrite another's
// expectation.
func TestEveryGoldenIsOwnedByExactlyOneStep(t *testing.T) {
	owners := map[string][]string{}
	for _, scenario := range loadCommittedCorpus(t) {
		for _, step := range scenario.Steps {
			for _, expectation := range []Expectation{step.Stdout, step.Stderr} {
				if expectation.Golden == "" {
					continue
				}
				owners[expectation.Golden] = append(owners[expectation.Golden], scenario.Name+"/"+step.ID)
				if _, err := os.Stat(filepath.Join(".", expectation.Golden)); err != nil {
					t.Errorf("%s/%s references a missing golden: %v", scenario.Name, step.ID, err)
				}
				// Keeping goldens under golden/<scenario>/ means a deleted
				// scenario's residue is obvious.
				want := filepath.Join(GoldenDir, scenario.Name)
				if filepath.Dir(expectation.Golden) != want {
					t.Errorf("%s/%s golden %q should live under %s", scenario.Name, step.ID, expectation.Golden, want)
				}
			}
		}
	}
	for golden, holders := range owners {
		if len(holders) > 1 {
			t.Errorf("golden %s is claimed by %v", golden, holders)
		}
	}
}

// Normalizing a stream that is pinned empty erases nothing and hides the fact
// that the rule is stale.
func TestNormalizationsTargetAStreamTheStepPins(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		for _, step := range scenario.Steps {
			for _, rule := range step.Normalize {
				pinned := step.Stdout
				if rule.Stream == StreamStderr {
					pinned = step.Stderr
				}
				if pinned.Empty {
					t.Errorf("%s/%s normalizes %s, which the step pins empty",
						scenario.Name, step.ID, rule.Stream)
				}
			}
		}
	}
}

func TestNoGoldenIsOrphaned(t *testing.T) {
	orphans, err := OrphanedGoldens(".", loadCommittedCorpus(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 0 {
		t.Errorf("these goldens are referenced by no scenario: %v", orphans)
	}
}

func TestEveryDeclaredInputExistsUnderTheInputDirectory(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		for _, step := range scenario.Steps {
			if step.StdinFixture == "" {
				continue
			}
			if !strings.HasPrefix(step.StdinFixture, InputDir+"/") {
				t.Errorf("%s/%s: stdin fixture %q should live under %s/",
					scenario.Name, step.ID, step.StdinFixture, InputDir)
			}
			if _, err := os.Stat(filepath.Join(".", step.StdinFixture)); err != nil {
				t.Errorf("%s/%s: %v", scenario.Name, step.ID, err)
			}
		}
	}
}

// The corpus is committed, so a secret-bearing value in a manifest would be a
// secret in the repository.
func TestNoManifestCarriesASecretBearingValue(t *testing.T) {
	forbidden := []string{"SECRET", "NSEC", "PRIVATE", "PRIVKEY", "PASSWORD", "TOKEN", "BUNKER"}
	for _, scenario := range loadCommittedCorpus(t) {
		for _, step := range scenario.Steps {
			for name := range step.Env.Set {
				upper := strings.ToUpper(name)
				for _, word := range forbidden {
					if strings.Contains(upper, word) {
						t.Errorf("%s/%s sets %s, which must never be committed", scenario.Name, step.ID, name)
					}
				}
			}
			for _, argument := range step.Argv {
				lowered := strings.ToLower(argument)
				if strings.HasPrefix(lowered, "nsec1") || strings.Contains(lowered, "bunker://") {
					t.Errorf("%s/%s argv carries key material: %q", scenario.Name, step.ID, argument)
				}
				// An absolute path would bind the corpus to one machine.
				if strings.HasPrefix(argument, "/") {
					t.Errorf("%s/%s argv carries an absolute path: %q", scenario.Name, step.ID, argument)
				}
			}
		}
	}
}

// A scenario that declares itself a dry run must not contain a step that could
// publish. The declaration is the safety property; the argv is the mechanism.
func TestDryRunScenariosNeverPublish(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		if !scenario.Backend.DryRun {
			continue
		}
		for _, step := range scenario.Steps {
			if !contains(step.Argv, "--recipient") {
				continue
			}
			if !contains(step.Argv, "--dry-run") {
				t.Errorf("%s/%s addresses a coordinator without --dry-run in a dry-run scenario",
					scenario.Name, step.ID)
			}
		}
	}
}

// Every committed scenario must have an adapter that can run it. A manifest
// nothing executes reads as coverage while proving nothing.
//
// A live scenario is accepted here only as *validated, not executed*: this test
// runs untagged, with no Docker and no relays, so it checks that the live
// scenario is well formed and that the machinery to run it is committed —
// the tagged adapter, the script, and the make target. Whether it passes is
// answered by `make compat-live`, never here.
func TestEveryCommittedScenarioHasAnAdapter(t *testing.T) {
	hermetic, process, live := 0, 0, 0
	for _, scenario := range loadCommittedCorpus(t) {
		switch scenario.Tier {
		case TierHermetic:
			hermetic++
			if scenario.Backend.Profile == ProfileRelay {
				t.Errorf("%s declares a relay backend outside the live tier", scenario.Name)
			}
		case TierProcess:
			process++
			if scenario.Backend.Profile == ProfileRelay {
				t.Errorf("%s declares a relay backend outside the live tier", scenario.Name)
			}
		case TierLive:
			live++
			// The schema already ties the relay profile to the live tier; this
			// restates it as a corpus property so a future profile cannot make
			// a live scenario run against local fixtures.
			if scenario.Backend.Profile != ProfileRelay {
				t.Errorf("%s is a live scenario with the %s backend", scenario.Name, scenario.Backend.Profile)
			}
		default:
			t.Errorf("%s declares tier %s, for which no adapter is committed yet", scenario.Name, scenario.Tier)
		}
	}
	if hermetic == 0 || process == 0 {
		t.Errorf("the corpus must exercise both committed tiers, got %d hermetic and %d process", hermetic, process)
	}
	if live == 0 {
		return
	}
	// A live scenario with no way to run it is the failure this guard exists
	// for: it would be reported as corpus coverage and never executed.
	for _, required := range []string{
		"compat_live_test.go",
		filepath.Join("..", "..", "..", "scripts", "run-bd-compat-live.sh"),
	} {
		if _, err := os.Stat(required); err != nil {
			t.Errorf("the corpus commits %d live scenario(s) but %s is missing: %v", live, required, err)
		}
	}
	makefile, err := os.ReadFile(filepath.Join("..", "..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(makefile), "compat-live:") {
		t.Error("the corpus commits a live scenario but the Makefile has no compat-live target")
	}
}

// The mandatory gate must never execute a live scenario, and must never be
// able to. `make compat` runs untagged, so the tagged adapter is the only
// thing that can build a relay-backed workspace.
func TestTheUntaggedWorkspaceBuilderRefusesTheRelayProfile(t *testing.T) {
	builder := NewWorkspaceBuilder(filepath.Join("..", "..", ".."))
	_, err := builder.Create(context.Background(), Scenario{
		Schema: ScenarioSchema, Name: "relay-attempt", Tier: TierLive,
		Backend:  BackendSpec{Profile: ProfileRelay},
		Criteria: []string{"a relay backend must never be built by the untagged tier"},
		Steps: []Step{{
			ID: "show", Argv: []string{"show", "bd-a3f8"}, ExpectedExit: 0,
			Stdout:   Expectation{Empty: true},
			Stderr:   Expectation{Empty: true},
			Coverage: []CoverageDeclaration{{Command: "show", Asserts: []Assertion{AssertExit}}},
		}},
	})
	if err == nil {
		t.Fatal("the untagged builder must refuse to build a relay-backed workspace")
	}
}

// The process tier exists to prove that crossing the operating-system boundary
// changes nothing. Where a process scenario runs the same command against the
// same evidence as a hermetic one, the two goldens must be byte-identical: a
// difference would be a real finding about argv, streams, or the environment.
func TestProcessTierMatchesTheInProcessTier(t *testing.T) {
	for _, pair := range [][2]string{
		{"golden/process-smoke/show-text.stdout", "golden/solo-lifecycle/show-text.stdout"},
		{"golden/process-smoke/export-streams.stdout", "golden/interchange-roundtrip/export.stdout"},
		{"golden/process-smoke/export-streams.stderr", "golden/interchange-roundtrip/export.stderr"},
		{"golden/process-stub-matrix/dolt-json.stderr", "golden/stub-matrix/dolt.stderr"},
	} {
		assertGoldensIdentical(t, pair[0], pair[1])
	}
}

// Cooking the same formula twice must produce the same proto, so the digest a
// pour later refers to is stable. The two goldens differ only in the artifact
// path, which the scenario normalizes away.
func TestCookIsProvedDeterministicByItsGoldens(t *testing.T) {
	assertGoldensIdentical(t, "golden/formula-molecule/cook.stdout", "golden/formula-molecule/cook-again.stdout")
}

// Two agents racing for one task must compute the same base revision. If they
// did not, both could be accepted and the coordinator would not be the only
// arbiter.
func TestCompetingClaimsShareOneBaseRevision(t *testing.T) {
	assertGoldensIdentical(t, "golden/agent-fleet/claim-first.stdout", "golden/agent-fleet/claim-second.stdout")
}

func assertGoldensIdentical(t *testing.T, left, right string) {
	t.Helper()
	first, err := os.ReadFile(filepath.Join(".", left))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(".", right))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("%s and %s must be byte-identical\n--- %s ---\n%s\n--- %s ---\n%s",
			left, right, left, first, right, second)
	}
}

// A stub must never be recorded as writing stdout, whatever else changes.
func TestStubScenarioPinsEmptyStdoutEverywhere(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		if scenario.Name != "stub-matrix" {
			continue
		}
		for _, step := range scenario.Steps {
			if !step.Stdout.Empty {
				t.Errorf("stub step %s must pin an empty stdout", step.ID)
			}
			if step.ExpectedExit != 9 {
				t.Errorf("stub step %s expects exit %d, want 9", step.ID, step.ExpectedExit)
			}
		}
		return
	}
	t.Fatal("the stub matrix scenario is missing from the corpus")
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// A backend control action is performed by the tier's adapter, and only the
// live adapter implements one. A control step in a hermetic or process
// scenario would therefore be a manifest nothing can execute, which reads as
// coverage while proving nothing.
func TestBackendControlStepsOnlyAppearInTheLiveTier(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		for _, step := range scenario.Steps {
			if step.Control == nil {
				continue
			}
			if scenario.Tier != TierLive {
				t.Errorf("%s/%s declares a %s control action in the %s tier",
					scenario.Name, step.ID, step.Control.Kind, scenario.Tier)
			}
			if len(step.Coverage) != 0 {
				t.Errorf("%s/%s is a control step and must certify no cataloged command",
					scenario.Name, step.ID)
			}
		}
		// Piping one step's output into the next is only meaningful when both
		// really ran, so the reference must stay inside its own scenario.
		ids := map[string]bool{}
		for _, step := range scenario.Steps {
			ids[step.ID] = true
		}
		for _, step := range scenario.Steps {
			if step.StdinFromStep != "" && !ids[step.StdinFromStep] {
				t.Errorf("%s/%s pipes stdin from %q, which is not a step of this scenario",
					scenario.Name, step.ID, step.StdinFromStep)
			}
		}
	}
}

// The mandatory catalog gate runs untagged, with no Docker and no relays, so a
// live scenario is validated there but never executed. Its declarations must
// stay supplemental: if they counted, committing a live manifest would mark a
// command as certified that nothing in the untagged build had run.
func TestLiveScenariosContributeNoMandatoryCoverage(t *testing.T) {
	for _, scenario := range loadCommittedCorpus(t) {
		if scenario.Tier != TierLive {
			continue
		}
		if covered := scenario.CoveredCommands(); len(covered) != 0 {
			t.Errorf("%s contributes %v to the mandatory coverage gate", scenario.Name, covered)
		}
		if declared := scenario.DeclaredCommands(); len(declared) == 0 {
			t.Errorf("%s declares no supplemental live evidence at all", scenario.Name)
		}
	}
}
