package team

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// Criterion (i): a team can export its complete canonical and projected state
// without access to the hosted UI provider.
//
// The criterion contains two nouns, and they have different answers. Reporting
// one number for both would be the dishonest move, so this suite separates
// them:
//
//   - CANONICAL state — the signed events themselves. There is no provider to
//     lose access to: the events are on relays, and a team that holds nothing
//     but its repository coordinate can fetch them and rebuild everything.
//     Proved here by reconstructing the whole configured team from a relay and
//     nothing else, then confirming the reconstruction resolves.
//   - PROJECTED state — the interchange export. It runs entirely locally from
//     the index, needs no network at all, is deterministic, and fails closed on
//     unproven coverage. But its schema is the Beads-shaped projection: issues,
//     dependencies, labels, comments, memories, and import batches. It does NOT
//     carry the team's workflow, projects, cycles, saved views, templates, or
//     team policy, and `--full` does not add them — it admits declared
//     extensions, and no CLI supplies any.
//
// The second bullet is asserted, not merely described, so nobody has to take
// the ledger's word for the boundary.
func TestTeamExportsItsStateWithNoHostedProvider(t *testing.T) {
	f := newTeamFixture(t)
	f.publishWholeConfiguration()
	f.workItem("task-export-1", f.projectCoordinate, f.cycleCoordinate, false, f.at.Add(time.Hour))
	f.workItem("task-export-2", f.childProjectCoordinate, "", true, f.at.Add(2*time.Hour))

	// A brand new workspace: an empty index, a repository coordinate, and a
	// relay address. No service, no account, no provider. Everything below is
	// done from what that workspace recovered, because an export is only
	// provider-independent if the state behind it was.
	script := make([]gonostr.Event, 0, len(f.published))
	for _, event := range f.published {
		script = append(script, *event)
	}
	relay := fakerelay.Start(t, fakerelay.Script{Events: script, Behavior: fakerelay.BehaviorComplete})
	indexPath := filepath.Join(t.TempDir(), "recovered.db")
	report, err := f.refresh(indexPath, []string{relay.URL()}, f.at.Add(72*time.Hour).Unix(), false)
	if err != nil {
		t.Fatalf("relay-direct rebuild: %v", err)
	}
	if report.Incomplete {
		t.Fatalf("relay-direct rebuild was incomplete: %+v", report.Coverage)
	}
	recovered, _ := f.openIndex(indexPath)

	t.Run("canonical state comes back from a relay alone", func(t *testing.T) {
		// The configuration a team would have lost with a provider is all here.
		assertRoles(t, f, recovered)
		assertWorkflow(t, f, recovered)
		assertProjects(t, f, recovered)
		assertCycles(t, f, recovered)
	})

	t.Run("the projected export runs locally, deterministically, and fails closed", func(t *testing.T) {
		source := beads.IndexExportSource{Store: recovered}
		options := beads.ExportOptions{Repository: f.repository, EvaluatedAt: f.at.Add(72 * time.Hour)}

		var first bytes.Buffer
		report, err := beads.Export(f.ctx, source, &first, options)
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		if report.IssueCount == 0 {
			t.Fatalf("the export carried no issues: %+v", report)
		}

		var second bytes.Buffer
		if _, err := beads.Export(f.ctx, source, &second, options); err != nil {
			t.Fatal(err)
		}
		if first.String() != second.String() {
			t.Fatal("two exports of one generation differed")
		}

		// Fail-closed: an index with no active generation for a repository
		// cannot be exported at all, rather than exported as empty.
		emptyStore, _ := f.openIndex(filepath.Join(t.TempDir(), "empty.db"))
		var discard bytes.Buffer
		if _, err := beads.Export(f.ctx, beads.IndexExportSource{Store: emptyStore}, &discard, options); err == nil {
			t.Fatal("an export succeeded over a repository with no proven generation")
		}
	})

	t.Run("the projected export does not carry the team's configuration", func(t *testing.T) {
		var buffer bytes.Buffer
		if _, err := beads.Export(f.ctx, beads.IndexExportSource{Store: recovered}, &buffer, beads.ExportOptions{
			Repository: f.repository, Full: true, EvaluatedAt: f.at.Add(72 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		body := buffer.String()

		// This is the honest boundary, stated as a test so it cannot rot into a
		// claim nobody checks. If a later workstream teaches the export to carry
		// these families, this test fails and the ledger entry for criterion (i)
		// must be upgraded — which is exactly the intended failure.
		for name, coordinate := range map[string]string{
			"the project":     f.projectCoordinate,
			"the cycle":       f.cycleCoordinate,
			"the team":        f.team,
			"a saved view":    f.savedViews[0].Coordinate,
			"the template id": "weekly-report",
		} {
			if strings.Contains(body, coordinate) {
				t.Fatalf("%s appeared in a full interchange export; criterion (i) may now be stronger than PARTIAL", name)
			}
		}

		// And what it does carry is real: the record types are the Beads-shaped
		// projection, so the export is a usable handoff for that tooling.
		types := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var record struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("export line is not JSON: %v", err)
			}
			types[record.Type] = true
		}
		if len(types) == 0 {
			t.Fatal("the export produced no typed records")
		}
	})
}
