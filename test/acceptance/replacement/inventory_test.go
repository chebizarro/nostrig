package replacement

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The frozen replacement inventory (nostrig-u7yf, item 1 of nostrig-x7v).
//
// The plan committed to replacing a named set of Linear and Beads workflow
// categories. This package holds that set as data, proves every row cites a
// test that is real and live, and renders the master ledger from the same data
// so the document cannot drift from the manifest it describes.
//
// The three honesty rules the rest of this file exists to enforce:
//
//  1. A row must cite evidence that exists. Not a design document, not a
//     rollout narrative -- a test function or a spec file the suite runs.
//  2. A row that is not a GAP must cite at least one piece of evidence that
//     runs in CI on an ordinary push. Nightly live tiers are real and are
//     recorded, but a category proved only by a nightly job is not a category
//     proved continuously, and saying otherwise would be the exact overstatement
//     this workstream exists to prevent.
//  3. A row that claims less than full replacement must say what it does not
//     do, in its own words, and either point at an assertion that fails on the
//     day the limit is lifted or name the bead that tracks it. "PARTIAL" with
//     no scope is a claim disguised as a caveat.

var updateLedger = flag.Bool("update", false, "regenerate the generated region of the ledger document")

const (
	inventoryPath   = "inventory.json"
	inventorySchema = "manifest.replacement-inventory.v1"

	ledgerBeginMarker = "<!-- BEGIN GENERATED: inventory-table (regenerate: go test ./test/acceptance/replacement -update) -->"
	ledgerEndMarker   = "<!-- END GENERATED: inventory-table -->"
)

type inventory struct {
	Schema     string     `json:"schema"`
	Workstream string     `json:"workstream"`
	Item       string     `json:"item"`
	Plan       string     `json:"plan"`
	Ledger     string     `json:"ledger"`
	Categories []category `json:"categories"`
}

type category struct {
	Category       string     `json:"category"`
	Title          string     `json:"title"`
	Origin         string     `json:"origin"`
	PlanSection    string     `json:"plan_section"`
	DeliveredBy    []delivery `json:"delivered_by"`
	AcceptanceTest []citation `json:"acceptance_tests"`
	State          string     `json:"state"`
	PartialScope   *scope     `json:"partial_scope,omitempty"`
	DeferralBeads  []string   `json:"deferral_beads"`
	Notes          string     `json:"notes"`
}

type delivery struct {
	Workstream string   `json:"workstream"`
	Beads      []string `json:"beads"`
}

type scope struct {
	DeclaredLimits []string   `json:"declared_limits"`
	FailIfImproved []citation `json:"fail_if_improved"`
}

// citation is one piece of live evidence. `kind` selects the resolver; `gate`
// names the make target that runs it, which is what turns "this test exists"
// into "this test runs".
type citation struct {
	Kind    string `json:"kind"`
	Package string `json:"package,omitempty"`
	Test    string `json:"test,omitempty"`
	File    string `json:"file,omitempty"`
	Gate    string `json:"gate"`
}

func (c citation) String() string {
	switch c.Kind {
	case "go":
		return fmt.Sprintf("%s.%s (make %s)", c.Package, c.Test, c.Gate)
	default:
		if c.Test != "" {
			return fmt.Sprintf("%s :: %q (make %s)", c.File, c.Test, c.Gate)
		}
		return fmt.Sprintf("%s (make %s)", c.File, c.Gate)
	}
}

var (
	slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	beadPattern = regexp.MustCompile(`^nostrig-[a-z0-9]+$`)
	validStates = map[string]bool{"PASS": true, "PARTIAL": true, "GAP": true}
	validOrigin = map[string]bool{"linear": true, "beads": true, "both": true}
	// "sdk-ts" is the TypeScript SDK's vitest suite. It is a separate kind from
	// "web" because it is a separate pnpm project with its own suite definition:
	// resolving an sdk-ts citation against the browser's vitest config would
	// silently pass for a file the browser never runs.
	validKinds = map[string]bool{"go": true, "web": true, "web-e2e": true, "sdk-ts": true, "make": true}
)

func load(t *testing.T) inventory {
	t.Helper()
	body, err := os.ReadFile(inventoryPath)
	if err != nil {
		t.Fatalf("read %s: %v", inventoryPath, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var doc inventory
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("decode %s: %v", inventoryPath, err)
	}
	if doc.Schema != inventorySchema {
		t.Fatalf("inventory schema is %q, want %q", doc.Schema, inventorySchema)
	}
	if len(doc.Categories) == 0 {
		t.Fatal("the inventory names no categories")
	}
	return doc
}

func TestInventoryShapeIsWellFormedAndUnambiguous(t *testing.T) {
	doc := load(t)
	seen := map[string]bool{}
	for _, row := range doc.Categories {
		if !slugPattern.MatchString(row.Category) {
			t.Errorf("category %q is not a kebab-case slug", row.Category)
		}
		if seen[row.Category] {
			t.Errorf("category %q appears twice; one row per category or the ledger double-counts", row.Category)
		}
		seen[row.Category] = true
		if strings.TrimSpace(row.Title) == "" {
			t.Errorf("category %q has no title", row.Category)
		}
		if !validOrigin[row.Origin] {
			t.Errorf("category %q has origin %q, want linear|beads|both", row.Category, row.Origin)
		}
		if !validStates[row.State] {
			t.Errorf("category %q has state %q, want PASS|PARTIAL|GAP", row.Category, row.State)
		}
		if strings.TrimSpace(row.Notes) == "" {
			t.Errorf("category %q carries no note; every row has to say something falsifiable about itself", row.Category)
		}
		for _, item := range row.DeliveredBy {
			if strings.TrimSpace(item.Workstream) == "" {
				t.Errorf("category %q names a delivery with no workstream", row.Category)
			}
			if len(item.Beads) == 0 {
				t.Errorf("category %q names workstream %q with no bead", row.Category, item.Workstream)
			}
			for _, bead := range item.Beads {
				if !beadPattern.MatchString(bead) {
					t.Errorf("category %q cites malformed bead %q", row.Category, bead)
				}
			}
		}
		for _, bead := range row.DeferralBeads {
			if !beadPattern.MatchString(bead) {
				t.Errorf("category %q cites malformed deferral bead %q", row.Category, bead)
			}
		}
	}
}

func TestEveryStateCarriesTheEvidenceThatStateRequires(t *testing.T) {
	doc := load(t)
	for _, row := range doc.Categories {
		switch row.State {
		case "PASS":
			if row.PartialScope != nil {
				t.Errorf("category %q is PASS but declares a partial scope; a limit and a pass are not the same claim", row.Category)
			}
			if len(row.DeliveredBy) == 0 {
				t.Errorf("category %q is PASS but names no workstream that delivered it", row.Category)
			}
		case "PARTIAL":
			if len(row.DeliveredBy) == 0 {
				t.Errorf("category %q is PARTIAL but names no workstream that delivered it", row.Category)
			}
			if row.PartialScope == nil || len(row.PartialScope.DeclaredLimits) == 0 {
				t.Errorf("category %q is PARTIAL with no declared limit; that is a caveat with nothing in it", row.Category)
				continue
			}
			if len(row.PartialScope.FailIfImproved) == 0 && len(row.DeferralBeads) == 0 {
				t.Errorf("category %q is PARTIAL with neither a fail-if-improved assertion nor a deferral bead: nothing would notice if the limit changed", row.Category)
			}
		case "GAP":
			if len(row.DeferralBeads) == 0 {
				t.Errorf("category %q is a GAP with no bead tracking it; an unfiled gap is a forgotten gap", row.Category)
			}
			if row.PartialScope != nil {
				t.Errorf("category %q is a GAP and cannot also declare a partial scope", row.Category)
			}
		}
	}
}

// TestEveryCategoryCitesTheSectionOfThePlanItAnswers pins each row to text that
// is really in the plan. If the plan is edited so a committed category loses its
// wording, this fails rather than letting the ledger keep quoting a promise the
// plan no longer makes.
func TestEveryCategoryCitesTheSectionOfThePlanItAnswers(t *testing.T) {
	doc := load(t)
	root := repoRoot(t)
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(doc.Plan)))
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	plan := string(body)
	for _, row := range doc.Categories {
		if strings.TrimSpace(row.PlanSection) == "" {
			t.Errorf("category %q names no plan section", row.Category)
			continue
		}
		if !strings.Contains(plan, row.PlanSection) {
			t.Errorf("category %q cites plan section %q, which is not in %s", row.Category, row.PlanSection, doc.Plan)
		}
	}
}

// TestEveryCitedTestIsRealAndIsRunBySomething is the rule the item exists for.
func TestEveryCitedTestIsRealAndIsRunBySomething(t *testing.T) {
	doc := load(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	includes, e2eDir := webSuiteConfig(t, root)
	packages := map[string]map[string]goTestFunc{}

	resolve := func(t *testing.T, row category, label string, c citation) {
		t.Helper()
		if !validKinds[c.Kind] {
			t.Errorf("%s/%s: unknown citation kind %q", row.Category, label, c.Kind)
			return
		}
		if c.Gate == "" || !mk.has(c.Gate) {
			t.Errorf("%s/%s: citation %s names make target %q, which the Makefile does not define", row.Category, label, c, c.Gate)
			return
		}
		switch c.Kind {
		case "go":
			tests, ok := packages[c.Package]
			if !ok {
				var err error
				tests, err = goPackageTests(t, root, c.Package)
				if err != nil {
					t.Errorf("%s/%s: package %s cannot be read: %v", row.Category, label, c.Package, err)
					return
				}
				packages[c.Package] = tests
			}
			fn, ok := tests[c.Test]
			if !ok {
				t.Errorf("%s/%s: %s does not declare %s; the citation has drifted", row.Category, label, c.Package, c.Test)
				return
			}
			if !mk.runsPackage(t, root, c.Gate, c.Package) {
				t.Errorf("%s/%s: make %s does not run %s, so the citation names a gate that would not notice a regression", row.Category, label, c.Gate, c.Package)
			}
			if fn.constrained && !mk.passesBuildTag(t, root, c.Gate) {
				t.Errorf("%s/%s: %s is build-constrained but make %s passes no build tag, so the cited test never compiles there", row.Category, label, fn.file, c.Gate)
			}
		case "web", "web-e2e":
			rel := c.File
			if !strings.HasPrefix(rel, "web/") {
				t.Errorf("%s/%s: web citation %q is not under web/", row.Category, label, rel)
				return
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Errorf("%s/%s: %s does not exist", row.Category, label, rel)
				return
			}
			inner := strings.TrimPrefix(rel, "web/")
			if c.Kind == "web" && !matchesGlob(t, includes, inner) {
				t.Errorf("%s/%s: %s is not matched by the vitest include globs %v, so `make web-test` never runs it", row.Category, label, rel, includes)
			}
			if c.Kind == "web-e2e" && !strings.HasPrefix(inner, e2eDir+"/") {
				t.Errorf("%s/%s: %s is outside the Playwright testDir %q", row.Category, label, rel, e2eDir)
			}
			if c.Test != "" {
				body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				if err != nil {
					t.Errorf("%s/%s: read %s: %v", row.Category, label, rel, err)
					return
				}
				if !strings.Contains(string(body), c.Test) {
					t.Errorf("%s/%s: %s no longer contains the cited case %q", row.Category, label, rel, c.Test)
				}
			}
		case "make":
			if len(mk.commands(t, root, c.Gate)) == 0 {
				t.Errorf("%s/%s: make %s has an empty recipe", row.Category, label, c.Gate)
			}
		}
	}

	for _, row := range doc.Categories {
		if len(row.AcceptanceTest) == 0 {
			t.Errorf("category %q cites no acceptance test at all; that is an unproven claim and must be filed as a gap", row.Category)
			continue
		}
		for index, c := range row.AcceptanceTest {
			resolve(t, row, fmt.Sprintf("acceptance_tests[%d]", index), c)
		}
		if row.PartialScope != nil {
			for index, c := range row.PartialScope.FailIfImproved {
				resolve(t, row, fmt.Sprintf("fail_if_improved[%d]", index), c)
			}
		}
	}
}

// TestEveryDeliveredCategoryIsProvenOnAnOrdinaryPush separates continuous proof
// from nightly proof. A PASS or PARTIAL row must have at least one citation that
// CI runs on every change; the live tiers stay in the ledger, but they cannot be
// the only thing holding a category up.
func TestEveryDeliveredCategoryIsProvenOnAnOrdinaryPush(t *testing.T) {
	doc := load(t)
	root := repoRoot(t)
	mk := parseMakefile(t, root)
	ci := ciTargets(t, root)
	if len(ci) == 0 {
		t.Fatal("no make targets were found in the CI workflow; the continuous-proof rule would pass vacuously")
	}

	// Expand each CI target through its prerequisites: `make check` runs
	// `test`, `acceptance-team`, and the rest, and a citation naming any of
	// them is genuinely covered.
	covered := map[string]bool{}
	for target := range ci {
		for name := range mk.closure(target) {
			covered[name] = true
		}
	}

	for _, row := range doc.Categories {
		if row.State == "GAP" {
			continue
		}
		proven := false
		for _, c := range row.AcceptanceTest {
			if !covered[c.Gate] {
				continue
			}
			if c.Kind == "go" {
				tests, err := goPackageTests(t, root, c.Package)
				if err != nil {
					continue
				}
				if fn, ok := tests[c.Test]; ok && fn.constrained && !mk.passesBuildTag(t, root, c.Gate) {
					continue
				}
			}
			proven = true
			break
		}
		if !proven {
			names := citationList(row)
			t.Errorf("category %q (%s) is not proven by anything CI runs on a push; citations: %s", row.Category, row.State, names)
		}
	}
}

func citationList(row category) string {
	parts := make([]string, 0, len(row.AcceptanceTest))
	for _, c := range row.AcceptanceTest {
		parts = append(parts, c.String())
	}
	return strings.Join(parts, "; ")
}

// TestEveryAcceptanceSuiteIsClaimedByTheInventory closes the other direction.
// A new suite under test/acceptance that no category cites means the inventory
// has stopped describing the repository, which is how a closing ledger silently
// goes stale.
func TestEveryAcceptanceSuiteIsClaimedByTheInventory(t *testing.T) {
	doc := load(t)
	root := repoRoot(t)

	cited := map[string]bool{}
	for _, row := range doc.Categories {
		for _, c := range row.AcceptanceTest {
			if c.Kind == "go" {
				cited[c.Package] = true
			}
		}
		if row.PartialScope != nil {
			for _, c := range row.PartialScope.FailIfImproved {
				if c.Kind == "go" {
					cited[c.Package] = true
				}
			}
		}
	}

	base := filepath.Join(root, "test", "acceptance")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read acceptance suites: %v", err)
	}
	suites := []string{}
	rootHasTests := false
	for _, entry := range entries {
		if !entry.IsDir() {
			if strings.HasSuffix(entry.Name(), "_test.go") {
				rootHasTests = true
			}
			continue
		}
		if entry.Name() == "contracts" {
			continue
		}
		if entry.Name() == "replacement" {
			// This package is the rule, not a suite. Its SUBDIRECTORIES are
			// suites like any other and are held to the same rule: a walk that
			// exempted the workstream's own acceptance packages would be the
			// one place drift could hide.
			nested, err := os.ReadDir(filepath.Join(base, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			for _, inner := range nested {
				if !inner.IsDir() {
					continue
				}
				matches, _ := filepath.Glob(filepath.Join(base, entry.Name(), inner.Name(), "*_test.go"))
				if len(matches) > 0 {
					suites = append(suites, "test/acceptance/replacement/"+inner.Name())
				}
			}
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(base, entry.Name(), "*_test.go"))
		if len(matches) > 0 {
			suites = append(suites, "test/acceptance/"+entry.Name())
		}
	}
	if rootHasTests {
		suites = append(suites, "test/acceptance")
	}
	sort.Strings(suites)
	for _, suite := range suites {
		if !cited[suite] {
			t.Errorf("acceptance suite %s is cited by no inventory category; either it proves a category or the inventory has drifted", suite)
		}
	}
}
