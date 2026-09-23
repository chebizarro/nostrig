package envutil

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestLookupPrefersCanonicalValue(t *testing.T) {
	t.Setenv("MANIFEST_TEST_CANONICAL", "canonical")
	t.Setenv("NOSTRIG_TEST_CANONICAL", "legacy")

	if got := Get("MANIFEST_TEST_CANONICAL"); got != "canonical" {
		t.Fatalf("Get() = %q, want canonical", got)
	}
}

func TestLookupFallsBackToLegacyValue(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_FALLBACK", "legacy")

	if got := Get("MANIFEST_TEST_FALLBACK"); got != "legacy" {
		t.Fatalf("Get() = %q, want legacy", got)
	}
}

func TestLookupWarnsOnceForLegacyKey(t *testing.T) {
	var warnings bytes.Buffer
	previousWriter := warningWriter
	warningWriter = &warnings
	t.Cleanup(func() { warningWriter = previousWriter })
	t.Setenv("NOSTRIG_TEST_WARN_ONCE", "legacy")

	Get("MANIFEST_TEST_WARN_ONCE")
	Get("MANIFEST_TEST_WARN_ONCE")
	if got := strings.Count(warnings.String(), "NOSTRIG_TEST_WARN_ONCE is deprecated"); got != 1 {
		t.Fatalf("warning count = %d, want 1; output=%q", got, warnings.String())
	}
}

func TestLookupDoesNotAliasUnrelatedKeys(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_UNRELATED", "legacy")

	if got := Get("OTHER_TEST_UNRELATED"); got != "" {
		t.Fatalf("Get() = %q, want empty", got)
	}
}

// TestProductionEnvReadsUseCanonicalName is a rule test for nostrig-hqgr: every
// production-mode check must read the environment through the canonical
// ManifestEnvName constant. A hardcoded "MANIFEST_ENV" read is how the signer
// and daemon paths drift apart, so it fails here.
func TestProductionEnvReadsUseCanonicalName(t *testing.T) {
	if ManifestEnvName != "MANIFEST_ENV" {
		t.Fatalf("ManifestEnvName = %q, want %q", ManifestEnvName, "MANIFEST_ENV")
	}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := checkProdEnvDir(root, dir)
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
}

// TestProductionModePredicatesFailClosed is the second half of nostrig-hqgr.
// TestProductionEnvReadsUseCanonicalName pins the env var NAME; this one pins
// the accepted VALUE. Every check that derives production mode from
// ManifestEnvName must recognise both the canonical "production" and its
// abbreviation "prod" -- exactly what cliapp.IsProductionEnv accepts. A
// predicate that matches only "production" silently treats MANIFEST_ENV=prod as
// development: that was the live divergence, where cmd/manifest's Gitea-token
// guard stopped enforcing production for MANIFEST_ENV=prod while the signer and
// relay paths still refused raw secrets.
//
// This is structural rather than textual (nostrig-jecf). The round-4 version
// grepped each file for the literal "production" without "prod"; it was complete
// for the tree it shipped with but blind to a future predicate that avoided the
// literal, and could be fooled by a "prod" that appeared for an unrelated
// reason. Here we parse every non-test file under internal/ and cmd/ with
// go/ast, find each function that compares the ManifestEnvName value to string
// literals -- directly or through a local variable it was assigned into -- and
// require the set of literals it accepts to be EXACTLY {"prod", "production"}. A
// function that compares to "production" alone is missing "prod" and fails; so
// does one that adds a spelling nothing else honours. The canonical predicate is
// cliapp.IsProductionEnv -- route production checks through it rather than
// re-deriving the comparison, which is how the spellings drift.
//
// The comparison surface it recognises is deliberately wide (nostrig-ijoz): ==
// / != and switch against a string literal OR a package-level string constant,
// plus strings.EqualFold/Contains/HasPrefix/HasSuffix. And because a predicate
// could dodge all of those by reading the value in one function and comparing it
// in another, a completeness assertion requires any function that reads
// envutil.Get(ManifestEnvName) to be recognised as a predicate here or to be the
// canonical predicate itself -- otherwise the comparison, and its spellings,
// hide behind a helper this walk cannot follow.
//
// We pin the accepted-VALUE set rather than asserting a single canonical
// predicate because the tree legitimately carries two today
// (cliapp.IsProductionEnv and taskfabric.serveProductionMode), both outside this
// package and neither one this rule test may rewrite. The value-set form catches
// the same drift the single-predicate form would, without demanding a refactor
// this test cannot make.
func TestProductionModePredicatesFailClosed(t *testing.T) {
	acceptedProductionValues := []string{"prod", "production"}
	root := filepath.Join("..", "..")
	predicates := 0
	constCache := map[string]map[string]string{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if parseErr != nil {
				// A file that does not parse cannot host a predicate; syntax is
				// the build and vet gates' job, not this rule's.
				return nil
			}
			if !fileReferencesSelector(file, "ManifestEnvName") {
				return nil
			}
			constStrings := packageStringConsts(filepath.Dir(path), constCache)
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				accepted := manifestEnvComparisonValues(fn, constStrings)
				if len(accepted) == 0 {
					// The function makes no visible comparison of the env value.
					// If it nonetheless reads envutil.Get(ManifestEnvName), the
					// comparison has been hidden behind a helper (indirection);
					// require it to be the canonical predicate, or the accepted
					// spellings can drift where this rule cannot see them.
					if callsGetManifestEnv(fn) && !isCanonicalProductionPredicate(path, fn) {
						t.Errorf("%s: %s reads envutil.Get(ManifestEnvName) but the rule test cannot see it compare the value to any literal; "+
							"keep the production comparison in this function (==/!=, switch, or strings.EqualFold/Contains/HasPrefix/HasSuffix) "+
							"or route the check through cliapp.IsProductionEnv, so MANIFEST_ENV=prod cannot fail open behind a helper",
							filepath.ToSlash(path), fn.Name.Name)
					}
					continue
				}
				predicates++
				if !stringSetEquals(accepted, acceptedProductionValues) {
					t.Errorf("%s: %s compares the MANIFEST_ENV value to %v, but every production predicate must accept exactly %v; "+
						"route the check through cliapp.IsProductionEnv so MANIFEST_ENV=prod still fails closed",
						filepath.ToSlash(path), fn.Name.Name, sortedStringKeys(accepted), acceptedProductionValues)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
	if predicates == 0 {
		t.Fatal("no function compared the MANIFEST_ENV value to any literal; this rule would pass vacuously, " +
			"which usually means the production value is now read some way this test cannot see")
	}
}

// fileReferencesSelector reports whether the parsed file mentions a selector
// whose final identifier is name (e.g. envutil.ManifestEnvName). It is the cheap
// gate that keeps the per-function analysis off files that cannot host a
// production predicate.
func fileReferencesSelector(file *ast.File, name string) bool {
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel != nil && selector.Sel.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// manifestEnvComparisonValues returns the set of accepted string values a
// function compares the ManifestEnvName environment value against, whether
// directly (envutil.Get(envutil.ManifestEnvName) == "production") or through a
// local variable the value was assigned into (env := ...ManifestEnvName...; env
// == "prod"). The compared-to value may be a string literal or a package-level
// string constant (const prodEnv = "production"; env == prodEnv), resolved via
// constStrings. It reads the comparison forms the predicates in this tree could
// use: == / != operators, switch tags, and the strings equality/substring
// helpers (EqualFold, Contains, HasPrefix, HasSuffix). A function that never
// compares the value returns an empty set and is not treated as a predicate.
//
// It does not chase the value through user-defined helpers or across packages:
// the canonical predicate cliapp.IsProductionEnv lives outside this walk on
// purpose, which is why this rule pins the accepted VALUE set of the in-tree
// comparisons rather than asserting a single predicate. Indirection through a
// helper that reads envutil.Get(ManifestEnvName) but compares elsewhere is not
// silently missed: the caller's completeness assertion requires any function
// reading that value to be recognised here or to be the canonical predicate.
func manifestEnvComparisonValues(fn *ast.FuncDecl, constStrings map[string]string) map[string]struct{} {
	derived := manifestEnvDerivedIdents(fn)
	values := map[string]struct{}{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.BinaryExpr:
			if typed.Op != token.EQL && typed.Op != token.NEQ {
				return true
			}
			if literal, ok := acceptedComparisonValue(typed.Y, constStrings); ok && exprReadsManifestEnv(typed.X, derived) {
				values[literal] = struct{}{}
			}
			if literal, ok := acceptedComparisonValue(typed.X, constStrings); ok && exprReadsManifestEnv(typed.Y, derived) {
				values[literal] = struct{}{}
			}
		case *ast.SwitchStmt:
			if typed.Tag == nil || !exprReadsManifestEnv(typed.Tag, derived) {
				return true
			}
			for _, statement := range typed.Body.List {
				clause, ok := statement.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expression := range clause.List {
					if literal, ok := acceptedComparisonValue(expression, constStrings); ok {
						values[literal] = struct{}{}
					}
				}
			}
		case *ast.CallExpr:
			// strings.EqualFold(env, "Production") -- and the substring tests
			// strings.Contains/HasPrefix/HasSuffix -- are equality-shaped ways to
			// re-derive the predicate while avoiding the == this rule keys on. When
			// one argument reads the env value, the string arguments beside it (a
			// literal or a package-level const) are the accepted values.
			if !isStringMatchCall(typed.Fun) {
				return true
			}
			readsEnv := false
			for _, argument := range typed.Args {
				if exprReadsManifestEnv(argument, derived) {
					readsEnv = true
				}
			}
			if !readsEnv {
				return true
			}
			for _, argument := range typed.Args {
				if literal, ok := acceptedComparisonValue(argument, constStrings); ok {
					values[literal] = struct{}{}
				}
			}
		}
		return true
	})
	return values
}

// isStringMatchCall reports whether fun names one of the strings package helpers
// a production predicate could use to compare the env value: EqualFold (the
// case-insensitive == analog) or the substring tests Contains/HasPrefix/
// HasSuffix. It matches on the selected identifier alone, the same shape the
// EqualFold special case used, so a `strings.` receiver is not required.
func isStringMatchCall(fun ast.Expr) bool {
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok || selector.Sel == nil {
		return false
	}
	switch selector.Sel.Name {
	case "EqualFold", "Contains", "HasPrefix", "HasSuffix":
		return true
	default:
		return false
	}
}

// acceptedComparisonValue resolves the string value a predicate compares the env
// value against. It reads a direct string literal (== "production") and, for the
// named-constant form (const prodEnv = "production"; env == prodEnv), resolves a
// bare identifier through constStrings -- the package-level string constants of
// the package being analysed. Without this, an *ast.Ident RHS yields no value,
// the accepted set comes back empty, and the predicate goes uncounted -- exactly
// the blind spot that let a const-comparing third predicate hide from this rule.
func acceptedComparisonValue(expr ast.Expr, constStrings map[string]string) (string, bool) {
	if value, ok := stringLiteralValue(expr); ok {
		return value, true
	}
	if ident, ok := expr.(*ast.Ident); ok {
		if value, ok := constStrings[ident.Name]; ok {
			return value, true
		}
	}
	return "", false
}

// packageStringConsts returns the package-level string constants declared in the
// non-test .go files of dir, keyed by constant name. It resolves the
// named-constant comparison form for acceptedComparisonValue. internal/envutil
// is a leaf package, and this walks one package directory with go/parser rather
// than type-checking the whole internal/+cmd/ tree via packages.Load, which
// would be far heavier for a unit test and pull in an extra dependency; a
// package-level const with a string-literal value is resolvable from syntax
// alone. Results are memoised per directory in cache.
func packageStringConsts(dir string, cache map[string]map[string]string) map[string]string {
	if cached, ok := cache[dir]; ok {
		return cached
	}
	consts := map[string]string{}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			file, parseErr := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
			if parseErr != nil {
				continue
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					valueSpec, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for index, name := range valueSpec.Names {
						if index >= len(valueSpec.Values) {
							continue
						}
						if value, ok := stringLiteralValue(valueSpec.Values[index]); ok {
							consts[name.Name] = value
						}
					}
				}
			}
		}
	}
	cache[dir] = consts
	return consts
}

// callsGetManifestEnv reports whether the function body calls Get(...) (e.g.
// envutil.Get) with envutil.ManifestEnvName as an argument. Such a function
// reads the production env value; the completeness assertion uses this to catch
// a helper that reads the value but hides the comparison from the analyzer.
func callsGetManifestEnv(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if fun.Sel != nil {
				name = fun.Sel.Name
			}
		case *ast.Ident:
			name = fun.Name
		}
		if name != "Get" {
			return true
		}
		for _, argument := range call.Args {
			if exprReadsManifestEnv(argument, nil) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// isCanonicalProductionPredicate reports whether fn is cliapp.IsProductionEnv,
// the one predicate the completeness assertion exempts: it is the canonical
// production check every other path is meant to route through.
func isCanonicalProductionPredicate(path string, fn *ast.FuncDecl) bool {
	return fn.Name != nil && fn.Name.Name == "IsProductionEnv" &&
		strings.Contains(filepath.ToSlash(path), "internal/cliapp/")
}

// manifestEnvDerivedIdents collects, to a fixed point, the local identifiers
// that carry the ManifestEnvName value: a name assigned from an expression that
// reads ManifestEnvName, or from an already-derived name (env := Get(...); lower
// := strings.ToLower(env)), is itself derived.
func manifestEnvDerivedIdents(fn *ast.FuncDecl) map[string]struct{} {
	derived := map[string]struct{}{}
	for {
		changed := false
		mark := func(target ast.Expr) {
			ident, ok := target.(*ast.Ident)
			if !ok || ident.Name == "_" {
				return
			}
			if _, seen := derived[ident.Name]; !seen {
				derived[ident.Name] = struct{}{}
				changed = true
			}
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.AssignStmt:
				if len(typed.Lhs) == len(typed.Rhs) {
					for index, rhs := range typed.Rhs {
						if exprReadsManifestEnv(rhs, derived) {
							mark(typed.Lhs[index])
						}
					}
					return true
				}
				// a, b := f(...): a multi-value RHS taints every target.
				for _, rhs := range typed.Rhs {
					if exprReadsManifestEnv(rhs, derived) {
						for _, lhs := range typed.Lhs {
							mark(lhs)
						}
					}
				}
			case *ast.ValueSpec:
				for _, value := range typed.Values {
					if exprReadsManifestEnv(value, derived) {
						for _, ident := range typed.Names {
							mark(ident)
						}
					}
				}
			}
			return true
		})
		if !changed {
			break
		}
	}
	return derived
}

// exprReadsManifestEnv reports whether an expression subtree reads the
// ManifestEnvName value -- either by naming the constant selector directly or by
// referencing a local identifier already known to carry it.
func exprReadsManifestEnv(expr ast.Expr, derived map[string]struct{}) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.SelectorExpr:
			if typed.Sel != nil && typed.Sel.Name == "ManifestEnvName" {
				found = true
			}
		case *ast.Ident:
			if _, ok := derived[typed.Name]; ok {
				found = true
			}
		}
		return !found
	})
	return found
}

func stringLiteralValue(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

func stringSetEquals(set map[string]struct{}, want []string) bool {
	if len(set) != len(want) {
		return false
	}
	for _, value := range want {
		if _, ok := set[value]; !ok {
			return false
		}
	}
	return true
}

func sortedStringKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestManifestEnvReadsGoThroughEnvutil widens the rule above (nostrig-uywm):
// no MANIFEST_*/NOSTRIG_* variable may be read with a raw os.Getenv or
// os.LookupEnv anywhere under internal/ or cmd/. Every such read must go through
// envutil, so the deprecated NOSTRIG_* alias and its one-time warning apply on
// every command and cannot silently regress -- the indexer, dispatch, and swarm
// each drifted this way, honouring the alias for bd and `manifest task` and
// ignoring it for themselves. envutil is the one package that reads the
// environment directly, because that is its job.
func TestManifestEnvReadsGoThroughEnvutil(t *testing.T) {
	root := filepath.Join("..", "..")
	patterns := []string{
		`os.Getenv("MANIFEST_`, `os.LookupEnv("MANIFEST_`,
		`os.Getenv("NOSTRIG_`, `os.LookupEnv("NOSTRIG_`,
	}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if filepath.Base(path) == "envutil" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			for _, pattern := range patterns {
				if strings.Contains(text, pattern) {
					t.Errorf("%s reads a MANIFEST_*/NOSTRIG_* variable with %s...\"); use envutil.Lookup/Get so the deprecated alias and its warning apply",
						filepath.ToSlash(path), pattern)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
}

func checkProdEnvDir(root, dir string) error {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := checkProdEnvFileDir(filepath.Join(root, dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkProdEnvFileDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			continue
		}
		for _, spec := range parsed.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if value != "github.com/chebizarro/nostrig/internal/envutil" {
				continue
			}
			name := "envutil"
			if spec.Name != nil {
				name = spec.Name.Name
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			if strings.Contains(text, name+".Get(\"MANIFEST_ENV\")") || strings.Contains(text, name+".Lookup(\"MANIFEST_ENV\")") {
				return fmt.Errorf("%s reads the production env var with a hardcoded string; use %s.ManifestEnvName", filepath.ToSlash(path), name)
			}
		}
	}
	return nil
}
