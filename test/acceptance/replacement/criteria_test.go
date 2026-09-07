package replacement

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The Phase 3 criteria audit (nostrig-y1wj, item 3 of nostrig-x7v).
//
// The plan states eight acceptance criteria for Phase 3. Each was proved by the
// workstream designed to prove it, and after eleven workstreams nobody had
// checked whether all eight still hold TOGETHER, or whether the evidence they
// rest on still exists. This file is that check, and it is a rule rather than a
// document: the audit's rows are data, every citation in them is resolved
// against the tree, and the group target that runs them is derived from the same
// data rather than maintained beside it.
//
// Three properties are enforced here that a written audit could not have:
//
//  1. Every criterion cites evidence that exists and is run by something. A
//     criterion with no proving test is a GAP -- an unproven claim in the plan's
//     own acceptance list -- and it fails here rather than reading as prose.
//  2. The group target `make acceptance-phase3-criteria` really runs the union.
//     It is parsed, not trusted: a criterion that gains evidence without gaining
//     coverage fails.
//  3. The two ledgers agree. The inventory (item 1) and this audit describe the
//     same repository from different angles, and evidence cited by one and
//     unknown to the other means one of them has drifted.

const (
	criteriaPath   = "criteria.json"
	criteriaSchema = "manifest.phase3-criteria-audit.v1"

	criteriaBeginMarker = "<!-- BEGIN GENERATED: criteria-table (regenerate: go test ./test/acceptance/replacement -update) -->"
	criteriaEndMarker   = "<!-- END GENERATED: criteria-table -->"
)

type criteriaAudit struct {
	Schema      string      `json:"schema"`
	Workstream  string      `json:"workstream"`
	Item        string      `json:"item"`
	Plan        string      `json:"plan"`
	PlanSection string      `json:"plan_section"`
	Ledger      string      `json:"ledger"`
	Inventory   string      `json:"inventory"`
	GroupTarget string      `json:"group_target"`
	Inheritance inheritance `json:"inheritance"`
	Criteria    []criterion `json:"criteria"`
}

type inheritance struct {
	Note       string               `json:"note"`
	Assertions []inheritedAssertion `json:"assertions"`
}

type inheritedAssertion struct {
	Inherited       string   `json:"inherited"`
	Phase2Criterion string   `json:"phase2_criterion"`
	StillTrue       string   `json:"still_true"`
	Citation        citation `json:"citation"`
	TrackedBy       []string `json:"tracked_by"`
}

type criterion struct {
	ID               string     `json:"id"`
	Criterion        string     `json:"criterion"`
	OwningWorkstream string     `json:"owning_workstream"`
	Categories       []string   `json:"categories"`
	ProvingTests     []citation `json:"proving_tests"`
	State            string     `json:"state"`
	PartialScope     *scope     `json:"partial_scope,omitempty"`
	DeferralBeads    []string   `json:"deferral_beads"`
	Notes            string     `json:"notes"`
}

func loadCriteria(t *testing.T) criteriaAudit {
	t.Helper()
	body, err := os.ReadFile(criteriaPath)
	if err != nil {
		t.Fatalf("read %s: %v", criteriaPath, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var doc criteriaAudit
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("decode %s: %v", criteriaPath, err)
	}
	if doc.Schema != criteriaSchema {
		t.Fatalf("criteria schema is %q, want %q", doc.Schema, criteriaSchema)
	}
	return doc
}

// TestTheAuditCoversEveryCriterionThePlanStates is the first rule, and it is the
// one that makes the audit an audit rather than a selection.
//
// The plan's criteria list is parsed out of the plan itself and matched against
// the rows one for one. A criterion added to the plan and not to the audit fails
// here; so does a row this audit invented.
func TestTheAuditCoversEveryCriterionThePlanStates(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(doc.Plan)))
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	stated := planCriteria(t, string(body), doc.PlanSection)
	if len(stated) == 0 {
		t.Fatalf("no criteria were found under %q; the audit would pass vacuously", doc.PlanSection)
	}
	if len(stated) != len(doc.Criteria) {
		t.Fatalf("the plan states %d criteria and the audit carries %d rows:\nplan=%v",
			len(stated), len(doc.Criteria), stated)
	}
	audited := map[string]bool{}
	for _, row := range doc.Criteria {
		audited[row.Criterion] = true
	}
	for _, want := range stated {
		if !audited[want] {
			t.Errorf("the plan states a criterion the audit does not carry:\n  %s", want)
		}
	}
}

// planCriteria extracts the bullet sentences under the criteria heading.
//
// Each bullet's criterion is the sentence up to the first full stop, because the
// plan annotates some of them afterwards with a PASS verdict and a rollout link.
// Taking the sentence rather than the line is what lets the audit quote the
// criterion without inheriting last year's annotation.
func planCriteria(t *testing.T, plan, heading string) []string {
	t.Helper()
	start := strings.Index(plan, heading)
	if start < 0 {
		t.Fatalf("the plan has no %q heading", heading)
	}
	rest := plan[start+len(heading):]
	if end := strings.Index(rest, "\n# "); end >= 0 {
		rest = rest[:end]
	}
	out := []string{}
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		sentence := strings.TrimSpace(strings.TrimPrefix(line, "- "))
		if index := strings.Index(sentence, ". "); index >= 0 {
			sentence = sentence[:index+1]
		}
		out = append(out, sentence)
	}
	return out
}

func TestEveryCriterionCitesEvidenceThatExistsAndRuns(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	includes, e2eDir := webSuiteConfig(t, root)

	for _, row := range doc.Criteria {
		if !validStates[row.State] {
			t.Errorf("criterion %q has state %q", row.ID, row.State)
		}
		if strings.TrimSpace(row.OwningWorkstream) == "" {
			t.Errorf("criterion %q names no owning workstream", row.ID)
		}
		if strings.TrimSpace(row.Notes) == "" {
			t.Errorf("criterion %q says nothing about itself", row.ID)
		}
		if len(row.ProvingTests) == 0 {
			// This is the GAP rule the item exists for: a criterion in the
			// plan's own acceptance list with nothing proving it is an unproven
			// claim, and it must be filed rather than left to read as prose.
			t.Errorf("criterion %q cites no proving test at all; that is a GAP and a bead", row.ID)
			continue
		}
		for index, c := range row.ProvingTests {
			resolveCitation(t, mk, root, includes, e2eDir, row.ID,
				fmt.Sprintf("proving_tests[%d]", index), c)
		}
		switch row.State {
		case "PASS":
			if row.PartialScope != nil {
				t.Errorf("criterion %q is PASS but declares a partial scope", row.ID)
			}
		case "PARTIAL":
			if row.PartialScope == nil || len(row.PartialScope.DeclaredLimits) == 0 {
				t.Errorf("criterion %q is PARTIAL with no declared limit", row.ID)
				continue
			}
			for index, c := range row.PartialScope.FailIfImproved {
				resolveCitation(t, mk, root, includes, e2eDir, row.ID,
					fmt.Sprintf("fail_if_improved[%d]", index), c)
			}
		}
	}
}

// TestEveryCriterionIsProvenBySomethingCIRunsOnAPush separates continuous proof
// from proof that exists. A criterion held up only by a nightly job is not a
// criterion held continuously.
func TestEveryCriterionIsProvenBySomethingCIRunsOnAPush(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	covered := map[string]bool{}
	for target := range ciTargets(t, root) {
		for name := range mk.closure(target) {
			covered[name] = true
		}
	}
	for _, row := range doc.Criteria {
		proven := false
		for _, c := range row.ProvingTests {
			if covered[c.Gate] {
				proven = true
				break
			}
		}
		if !proven {
			t.Errorf("criterion %q is not proven by anything CI runs on a push", row.ID)
		}
	}
}

// TestTheGroupTargetRunsEveryCitedGoTest is what keeps `make
// acceptance-phase3-criteria` honest.
//
// The recipe is parsed rather than trusted: every Go citation's package must
// appear in the package list and its test name in the -run alternation. A
// criterion that gains evidence and does not gain coverage fails here, which is
// the only thing that stops the group target from slowly becoming a subset.
func TestTheGroupTargetRunsEveryCitedGoTest(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	if !mk.has(doc.GroupTarget) {
		t.Fatalf("the Makefile defines no %s target", doc.GroupTarget)
	}
	recipe := strings.Join(mk.commands(t, root, doc.GroupTarget), "\n")

	run := regexp.MustCompile(`-run '\^\(([^)]*)\)\$\$?'`).FindStringSubmatch(recipe)
	if run == nil {
		t.Fatalf("the %s recipe has no -run alternation to check", doc.GroupTarget)
	}
	named := map[string]bool{}
	for _, name := range strings.Split(run[1], "|") {
		named[strings.TrimSpace(name)] = true
	}
	// The package list is compared field by field rather than by substring, so
	// a package name that merely happens to be a prefix of another cannot pass
	// for it.
	listed := map[string]bool{}
	for _, field := range strings.Fields(recipe) {
		field = strings.TrimSuffix(strings.Trim(field, "\\"), "/")
		if strings.HasPrefix(field, "./") {
			listed[strings.TrimPrefix(field, "./")] = true
		}
	}

	cited := []citation{}
	for _, row := range doc.Criteria {
		cited = append(cited, row.ProvingTests...)
	}
	for _, assertion := range doc.Inheritance.Assertions {
		cited = append(cited, assertion.Citation)
	}
	for _, c := range cited {
		if c.Kind != "go" {
			continue
		}
		if !named[c.Test] {
			t.Errorf("%s does not name %s in its -run alternation", doc.GroupTarget, c.Test)
		}
		if !listed[c.Package] {
			t.Errorf("%s does not list package ./%s", doc.GroupTarget, c.Package)
		}
	}

	// And nothing else: a target that ran extra tests would be reporting a
	// broader result than the audit claims.
	for name := range named {
		found := false
		for _, c := range cited {
			if c.Kind == "go" && c.Test == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s runs %s, which no criterion cites", doc.GroupTarget, name)
		}
	}
}

// TestTheInheritedPhase2LimitsAreStillTrue re-resolves the two Phase 2 partials
// Phase 3 inherited.
//
// Both are held by an assertion that fails on the day the deferral is lifted, so
// re-resolving them is how this audit notices an inherited limit quietly ceasing
// to be true -- which would be good news, and would still make this ledger wrong.
func TestTheInheritedPhase2LimitsAreStillTrue(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	includes, e2eDir := webSuiteConfig(t, root)

	if len(doc.Inheritance.Assertions) != 2 {
		t.Fatalf("Phase 2 handed Phase 3 two limited criteria; the audit inherits %d",
			len(doc.Inheritance.Assertions))
	}
	for index, assertion := range doc.Inheritance.Assertions {
		if strings.TrimSpace(assertion.StillTrue) == "" {
			t.Errorf("inherited limit %q does not say what is still true", assertion.Inherited)
		}
		resolveCitation(t, mk, root, includes, e2eDir, "inheritance",
			fmt.Sprintf("assertions[%d]", index), assertion.Citation)
	}
}

// TestTheTwoLedgersAgree is the cross-check the item asks for.
//
// The inventory and the criteria audit describe one repository from two angles:
// the inventory by replacement category, this audit by the plan's own acceptance
// list. They have to rest on the same evidence. A criterion citing a test the
// inventory has never heard of means one ledger has moved and the other has not,
// and the brief is explicit that the inconsistency is itself the defect.
func TestTheTwoLedgersAgree(t *testing.T) {
	doc := loadCriteria(t)
	inventoryDoc := load(t)

	known := map[string]bool{}
	categories := map[string]bool{}
	record := func(c citation) {
		known[citationKey(c)] = true
	}
	for _, row := range inventoryDoc.Categories {
		categories[row.Category] = true
		for _, c := range row.AcceptanceTest {
			record(c)
		}
		if row.PartialScope != nil {
			for _, c := range row.PartialScope.FailIfImproved {
				record(c)
			}
		}
	}

	for _, row := range doc.Criteria {
		if len(row.Categories) == 0 {
			t.Errorf("criterion %q names no inventory category, so the two ledgers do not meet", row.ID)
		}
		for _, name := range row.Categories {
			if !categories[name] {
				t.Errorf("criterion %q names inventory category %q, which does not exist", row.ID, name)
			}
		}
		for _, c := range row.ProvingTests {
			if !known[citationKey(c)] {
				t.Errorf("criterion %q rests on %s, which the inventory does not cite anywhere; "+
					"one of the two ledgers has drifted", row.ID, c)
			}
		}
	}
	for _, assertion := range doc.Inheritance.Assertions {
		if !known[citationKey(assertion.Citation)] {
			t.Errorf("inherited limit %q rests on %s, which the inventory does not cite",
				assertion.Inherited, assertion.Citation)
		}
	}
}

func citationKey(c citation) string {
	if c.Kind == "go" {
		return "go|" + c.Package + "|" + c.Test
	}
	return c.Kind + "|" + c.File
}

// resolveCitation is the shared resolver the inventory rule uses, applied to one
// audit citation.
func resolveCitation(t *testing.T, mk *makefile, root string, includes []string, e2eDir, row, label string, c citation) {
	t.Helper()
	if !validKinds[c.Kind] {
		t.Errorf("%s/%s: unknown citation kind %q", row, label, c.Kind)
		return
	}
	if c.Gate == "" || !mk.has(c.Gate) {
		t.Errorf("%s/%s: %s names make target %q, which the Makefile does not define", row, label, c, c.Gate)
		return
	}
	switch c.Kind {
	case "go":
		tests, err := goPackageTests(t, root, c.Package)
		if err != nil {
			t.Errorf("%s/%s: package %s cannot be read: %v", row, label, c.Package, err)
			return
		}
		fn, ok := tests[c.Test]
		if !ok {
			t.Errorf("%s/%s: %s does not declare %s; the citation has drifted", row, label, c.Package, c.Test)
			return
		}
		if !mk.runsPackage(t, root, c.Gate, c.Package) {
			t.Errorf("%s/%s: make %s does not run %s", row, label, c.Gate, c.Package)
		}
		if fn.constrained && !mk.passesBuildTag(t, root, c.Gate) {
			t.Errorf("%s/%s: %s is build-constrained but make %s passes no build tag", row, label, fn.file, c.Gate)
		}
	case "sdk-ts":
		rel := c.File
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s/%s: %s does not exist", row, label, rel)
			return
		}
		const prefix = "sdk/ts/manifest/"
		if !strings.HasPrefix(rel, prefix) {
			t.Errorf("%s/%s: %s is not inside the TypeScript SDK", row, label, rel)
			return
		}
		if !matchesGlob(t, sdkTsSuiteConfig(t, root), strings.TrimPrefix(rel, prefix)) {
			t.Errorf("%s/%s: %s is not matched by the TypeScript SDK's vitest includes", row, label, rel)
		}
		if c.Test != "" {
			body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Errorf("%s/%s: read %s: %v", row, label, rel, err)
				return
			}
			if !strings.Contains(string(body), c.Test) {
				t.Errorf("%s/%s: %s no longer contains the cited case %q", row, label, rel, c.Test)
			}
		}
	case "web", "web-e2e":
		rel := c.File
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s/%s: %s does not exist", row, label, rel)
			return
		}
		inner := strings.TrimPrefix(rel, "web/")
		if c.Kind == "web" && !matchesGlob(t, includes, inner) {
			t.Errorf("%s/%s: %s is not matched by the vitest includes", row, label, rel)
		}
		if c.Kind == "web-e2e" && !strings.HasPrefix(inner, e2eDir+"/") {
			t.Errorf("%s/%s: %s is outside the Playwright testDir", row, label, rel)
		}
		if c.Test != "" {
			body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Errorf("%s/%s: read %s: %v", row, label, rel, err)
				return
			}
			if !strings.Contains(string(body), c.Test) {
				t.Errorf("%s/%s: %s no longer contains the cited case %q", row, label, rel, c.Test)
			}
		}
	}
}

// --- the rendered ledger ---

func renderCriteriaTable(doc criteriaAudit) string {
	counts := map[string]int{}
	for _, row := range doc.Criteria {
		counts[row.State]++
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\n", criteriaBeginMarker)
	fmt.Fprintf(&out, "_Generated from [`test/acceptance/replacement/criteria.json`](../../test/acceptance/replacement/criteria.json). Do not edit this region by hand; run `go test ./test/acceptance/replacement -update`._\n\n")
	fmt.Fprintf(&out, "**%d criteria: %d PASS, %d PARTIAL, %d GAP.** Group target: `make %s` (in `make check`).\n\n",
		len(doc.Criteria), counts["PASS"], counts["PARTIAL"], counts["GAP"], doc.GroupTarget)
	fmt.Fprintf(&out, "| Criterion | Owning workstream | Proving tests | State |\n")
	fmt.Fprintf(&out, "| --- | --- | --- | --- |\n")
	for _, row := range doc.Criteria {
		tests := make([]string, 0, len(row.ProvingTests))
		for _, c := range row.ProvingTests {
			tests = append(tests, "`"+cellText(c)+"`")
		}
		limits := ""
		if row.PartialScope != nil {
			parts := make([]string, 0, len(row.PartialScope.DeclaredLimits))
			for _, limit := range row.PartialScope.DeclaredLimits {
				parts = append(parts, escapeCell(limit))
			}
			limits = "<br><br>_Declared limits:_<br>" + strings.Join(parts, "<br>")
		}
		fmt.Fprintf(&out, "| **%s**<br>%s | %s | %s | **%s**%s |\n",
			row.ID, escapeCell(row.Criterion), escapeCell(row.OwningWorkstream),
			strings.Join(tests, "<br>"), row.State, limits)
	}
	fmt.Fprintf(&out, "\n### Inherited Phase 2 limits\n\n")
	fmt.Fprintf(&out, "%s\n\n", escapeCell(doc.Inheritance.Note))
	fmt.Fprintf(&out, "| Inherited limit | Phase 2 criterion | Still true today | Fail-if-improved assertion |\n")
	fmt.Fprintf(&out, "| --- | --- | --- | --- |\n")
	for _, assertion := range doc.Inheritance.Assertions {
		fmt.Fprintf(&out, "| %s | %s | %s | `%s` |\n",
			escapeCell(assertion.Inherited), escapeCell(assertion.Phase2Criterion),
			escapeCell(assertion.StillTrue), cellText(assertion.Citation))
	}
	fmt.Fprintf(&out, "\n%s", criteriaEndMarker)
	return out.String()
}

func TestCriteriaLedgerMatchesTheAudit(t *testing.T) {
	doc := loadCriteria(t)
	root := repoRoot(t)
	path := filepath.Join(root, filepath.FromSlash(doc.Ledger))
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	text := string(body)
	begin := strings.Index(text, criteriaBeginMarker)
	end := strings.Index(text, criteriaEndMarker)
	if begin < 0 || end < 0 || end < begin {
		t.Fatalf("%s does not carry the generated region markers", doc.Ledger)
	}
	current := text[begin : end+len(criteriaEndMarker)]
	rendered := renderCriteriaTable(doc)
	if current == rendered {
		return
	}
	if *updateLedger {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is local-only: CI must never rewrite the ledger it verifies")
		}
		updated := text[:begin] + rendered + text[end+len(criteriaEndMarker):]
		if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
			t.Fatalf("write ledger: %v", err)
		}
		t.Logf("regenerated the generated region of %s", doc.Ledger)
		return
	}
	t.Errorf("%s has drifted from criteria.json; regenerate with `go test ./test/acceptance/replacement -update`", doc.Ledger)
}

var _ = sort.Strings
