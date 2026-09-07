package replacement

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The master ledger, docs/acceptance/phase3-replacement-inventory.md, is
// hand-written prose around one generated region. The decision, recorded here
// because it is the kind of thing a later reader will want justified:
//
//   - The TABLE is generated from inventory.json and compared byte for byte.
//     A table maintained by hand beside a manifest is a table that eventually
//     disagrees with it, and the disagreement is silent.
//   - The NARRATIVE is hand-written. A generator cannot say why a limit is the
//     right limit, and a ledger that only listed statuses would be a worse
//     document than the manifest it renders.
//
// Regenerate with: go test ./test/acceptance/replacement -update

func renderLedgerTable(doc inventory) string {
	rows := append([]category(nil), doc.Categories...)
	sort.SliceStable(rows, func(i, j int) bool {
		order := map[string]int{"GAP": 0, "PARTIAL": 1, "PASS": 2}
		if order[rows[i].State] != order[rows[j].State] {
			return order[rows[i].State] < order[rows[j].State]
		}
		return rows[i].Category < rows[j].Category
	})

	counts := map[string]int{}
	for _, row := range rows {
		counts[row.State]++
	}

	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\n", ledgerBeginMarker)
	fmt.Fprintf(&out, "_Generated from [`test/acceptance/replacement/inventory.json`](../../test/acceptance/replacement/inventory.json). Do not edit this region by hand; run `go test ./test/acceptance/replacement -update`._\n\n")
	fmt.Fprintf(&out, "**%d categories: %d PASS, %d PARTIAL, %d GAP.**\n\n",
		len(rows), counts["PASS"], counts["PARTIAL"], counts["GAP"])
	fmt.Fprintf(&out, "| Category | Origin | State | Delivered by | Live evidence | Declared limits / deferrals |\n")
	fmt.Fprintf(&out, "| --- | --- | --- | --- | --- | --- |\n")
	for _, row := range rows {
		beads := []string{}
		for _, item := range row.DeliveredBy {
			beads = append(beads, item.Beads...)
		}
		delivered := "—"
		if len(beads) > 0 {
			delivered = "`" + strings.Join(beads, "` `") + "`"
		}
		evidence := []string{}
		for _, c := range row.AcceptanceTest {
			evidence = append(evidence, "`"+cellText(c)+"`")
		}
		limits := []string{}
		if row.PartialScope != nil {
			for _, limit := range row.PartialScope.DeclaredLimits {
				limits = append(limits, escapeCell(limit))
			}
			for _, c := range row.PartialScope.FailIfImproved {
				limits = append(limits, "fails-if-improved: `"+cellText(c)+"`")
			}
		}
		if len(row.DeferralBeads) > 0 {
			limits = append(limits, "deferred: `"+strings.Join(row.DeferralBeads, "` `")+"`")
		}
		if len(limits) == 0 {
			limits = []string{"—"}
		}
		fmt.Fprintf(&out, "| **%s**<br>%s | %s | **%s** | %s | %s | %s |\n",
			row.Category, escapeCell(row.Title), row.Origin, row.State,
			delivered, strings.Join(evidence, "<br>"), strings.Join(limits, "<br>"))
	}
	fmt.Fprintf(&out, "\n%s", ledgerEndMarker)
	return out.String()
}

func cellText(c citation) string {
	switch c.Kind {
	case "go":
		return c.Package + "." + c.Test + " · make " + c.Gate
	case "make":
		return "make " + c.Gate
	default:
		if c.Test != "" {
			return c.File + " :: " + c.Test + " · make " + c.Gate
		}
		return c.File + " · make " + c.Gate
	}
}

func escapeCell(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "|", "\\|"), "\n", " ")
}

func TestLedgerTableMatchesTheInventory(t *testing.T) {
	doc := load(t)
	root := repoRoot(t)
	path := filepath.Join(root, filepath.FromSlash(doc.Ledger))
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	text := string(body)

	begin := strings.Index(text, ledgerBeginMarker)
	end := strings.Index(text, ledgerEndMarker)
	if begin < 0 || end < 0 || end < begin {
		t.Fatalf("%s does not carry the generated region markers", doc.Ledger)
	}
	current := text[begin : end+len(ledgerEndMarker)]
	rendered := renderLedgerTable(doc)
	if current == rendered {
		return
	}
	if *updateLedger {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is local-only: CI must never rewrite the ledger it verifies")
		}
		updated := text[:begin] + rendered + text[end+len(ledgerEndMarker):]
		if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
			t.Fatalf("write ledger: %v", err)
		}
		t.Logf("regenerated the generated region of %s", doc.Ledger)
		return
	}
	t.Errorf("%s has drifted from inventory.json; regenerate with `go test ./test/acceptance/replacement -update`", doc.Ledger)
}
