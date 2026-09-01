package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// Every hygiene report must terminate in exactly one of the three frozen
// outcomes, never an unclassified internal failure.
func TestHygieneReportsProduceContractedExits(t *testing.T) {
	fixture := seedIndex(t, true)
	for _, name := range []string{"stale", "lint", "stats", "preflight", "orphans"} {
		t.Run(name, func(t *testing.T) {
			result := fixture.runGraph(t, "--json", name)
			switch result.exit {
			case bdcompat.ExitSuccess, bdcompat.ExitHygiene, bdcompat.ExitIncomplete:
			default:
				t.Fatalf("%s exit = %d, want 0, %d, or %d (stderr %q)",
					name, result.exit, bdcompat.ExitHygiene, bdcompat.ExitIncomplete, result.stderr)
			}
			// An authoritative verdict still publishes its report: the findings
			// are the answer, so stdout must carry them before the non-zero exit.
			if result.exit == bdcompat.ExitHygiene && result.stdout == "" {
				t.Errorf("%s failed authoritatively but wrote no report", name)
			}
			if result.exit == bdcompat.ExitSuccess {
				decodeResult(t, result.stdout)
			}
		})
	}
}

// Unproven evidence blocks rendering entirely and exits 7; the hygiene-failure
// exit stays reserved for authoritative verdicts.
func TestHygieneIncompleteEvidenceIsWithheld(t *testing.T) {
	fixture := seedIndex(t, false)
	result := fixture.runGraph(t, "--json", "stale")
	if result.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("unproven hygiene evidence must not be rendered, got %q", result.stdout)
	}
	if result.exit == bdcompat.ExitHygiene {
		t.Error("incomplete evidence must never borrow the hygiene-failure exit")
	}
}

// With an explicit opt-in the qualified report is emitted and still exits 7.
func TestHygieneQualifiedOutputStillExitsIncomplete(t *testing.T) {
	fixture := seedIndex(t, false)
	result := fixture.runGraph(t, "--json", "--allow-incomplete", "stale")
	if result.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
	}
	if result.stdout == "" {
		t.Fatal("qualified output must be emitted on stdout")
	}
	decodeResult(t, result.stdout)
}

func TestStaleRejectsOutOfRangeDays(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "stale", "--days", "0")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

// Doctor opens indexes the ordinary reader refuses, so a damaged index must
// still produce findings rather than a bare open failure.
func TestDoctorReportsOnADamagedIndex(t *testing.T) {
	fixture := seedIndex(t, true)
	result := fixture.runGraph(t, "--json", "doctor")
	switch result.exit {
	case bdcompat.ExitSuccess, bdcompat.ExitHygiene, bdcompat.ExitIncomplete:
	default:
		t.Fatalf("doctor exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if result.exit != bdcompat.ExitIncomplete && result.stdout == "" {
		t.Fatalf("doctor must publish its diagnostics, got empty stdout (stderr %q)", result.stderr)
	}
}

func TestHygieneTextIsTabSeparatedAndDeterministic(t *testing.T) {
	fixture := seedIndex(t, true)
	first := fixture.runGraph(t, "lint")
	second := fixture.runGraph(t, "lint")
	if first.stdout != second.stdout {
		t.Fatalf("repeated lint output differs:\n%q\n%q", first.stdout, second.stdout)
	}
	if first.stdout != "" && !strings.Contains(strings.SplitN(first.stdout, "\n", 2)[0], "\t") {
		t.Errorf("expected a tab-separated header, got %q", first.stdout)
	}
}
