package replacement

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// This file is the resolver half of the frozen replacement inventory
// (nostrig-u7yf). Its whole reason to exist is that a citation which is only a
// string in a JSON file proves nothing: an inventory that named tests nobody
// runs would read exactly like an inventory that named tests everybody runs.
//
// So every citation is resolved against the repository as it is right now:
//
//   - a Go citation is resolved by PARSING the package's test sources and
//     finding a top-level `func TestX(t *testing.T)`. Reflection over a built
//     test binary would only ever see one package at a time; go/parser sees
//     every package the inventory names, needs no build, and reports the
//     containing file's build constraints, which is how a live-tier citation is
//     told apart from one that runs in the ordinary gate.
//   - a make citation is resolved by parsing the Makefile, following the
//     target's prerequisites, and following any script the recipe invokes,
//     until the cited package path (or `./...`) is found in something that
//     actually runs. A target that stopped running the package fails here.
//   - a web citation is resolved against the vitest include glob and the
//     Playwright testDir, so a file that moved out of the suite stops counting.
//
// None of this is decoration. Nine Phase 3 workstreams landed before this one;
// the risk this file exists to remove is a closing ledger that cites evidence
// which has quietly stopped existing.

// repoRoot is the module root, three directories above this package.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root %s has no go.mod: %v", root, err)
	}
	return root
}

// goTestFunc is one resolved Go test function.
type goTestFunc struct {
	file        string
	constrained bool // the containing file carries a //go:build constraint
}

// goPackageTests parses every *_test.go file in dir and returns the top-level
// test functions it declares. Parsing rather than building keeps this cheap and
// keeps build-constrained files visible: `go build` would simply drop them, and
// a dropped file is precisely the thing a live-tier citation must not become.
func goPackageTests(t *testing.T, root, pkg string) (map[string]goTestFunc, error) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(pkg))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	found := map[string]goTestFunc{}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		constrained := false
		for _, group := range file.Comments {
			for _, line := range group.List {
				if strings.HasPrefix(line.Text, "//go:build") {
					constrained = true
				}
			}
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			sel, ok := star.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "T" {
				continue
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || ident.Name != "testing" {
				continue
			}
			found[fn.Name.Name] = goTestFunc{file: pkg + "/" + name, constrained: constrained}
		}
	}
	return found, nil
}

// makefile is the parsed target graph: prerequisites and recipe lines.
type makefile struct {
	prereqs map[string][]string
	recipes map[string][]string
}

var makeRule = regexp.MustCompile(`^([A-Za-z0-9_./-]+)\s*:([^=].*|)$`)

func parseMakefile(t *testing.T, root string) *makefile {
	t.Helper()
	handle, err := os.Open(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("open Makefile: %v", err)
	}
	defer handle.Close()

	parsed := &makefile{prereqs: map[string][]string{}, recipes: map[string][]string{}}
	current := ""
	scanner := bufio.NewScanner(handle)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "\t") {
			if current != "" {
				parsed.recipes[current] = append(parsed.recipes[current], strings.TrimPrefix(line, "\t"))
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		match := makeRule.FindStringSubmatch(line)
		if match == nil {
			current = ""
			continue
		}
		target := match[1]
		if target == ".PHONY" {
			current = ""
			continue
		}
		current = target
		parsed.prereqs[target] = strings.Fields(match[2])
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	return parsed
}

func (m *makefile) has(target string) bool {
	_, ok := m.prereqs[target]
	return ok
}

// closure returns the target plus every target reachable through prerequisites.
func (m *makefile) closure(target string) map[string]bool {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(name string) {
		if seen[name] || !m.has(name) {
			return
		}
		seen[name] = true
		for _, prereq := range m.prereqs[name] {
			walk(prereq)
		}
	}
	walk(target)
	return seen
}

var scriptRef = regexp.MustCompile(`\./scripts/[A-Za-z0-9_.-]+\.sh`)

// commands returns every recipe line reachable from target, with the contents
// of any ./scripts/*.sh the recipes invoke appended. A target that delegates to
// a shell script still has to be shown to run the package it is cited for.
func (m *makefile) commands(t *testing.T, root, target string) []string {
	t.Helper()
	lines := []string{}
	for name := range m.closure(target) {
		lines = append(lines, m.recipes[name]...)
	}
	for _, line := range append([]string{}, lines...) {
		for _, ref := range scriptRef.FindAllString(line, -1) {
			body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(ref, "./"))))
			if err != nil {
				t.Fatalf("target %s invokes %s which cannot be read: %v", target, ref, err)
			}
			lines = append(lines, strings.Split(string(body), "\n")...)
		}
	}
	return lines
}

// runsPackage reports whether anything reachable from target actually runs the
// given Go package: either by naming it, or by running the whole module.
func (m *makefile) runsPackage(t *testing.T, root, target, pkg string) bool {
	t.Helper()
	needle := "./" + pkg
	for _, line := range m.commands(t, root, target) {
		if strings.Contains(line, needle) || strings.Contains(line, "./...") {
			return true
		}
		// A recursive pattern runs everything beneath it, which is how a
		// workstream's suites are gathered under one target. `./a/b/...` runs
		// `./a/b/c`, and a rule that did not know that would force every suite
		// to be named twice.
		for _, field := range strings.Fields(line) {
			field = strings.Trim(field, "\"'")
			if !strings.HasSuffix(field, "/...") {
				continue
			}
			if strings.HasPrefix(needle+"/", strings.TrimSuffix(field, "...")) {
				return true
			}
		}
	}
	return false
}

// passesBuildTag reports whether anything reachable from target passes a build
// tag. A citation whose file is build-constrained may only claim a target that
// compiles the tagged package; `go test ./...` never does.
func (m *makefile) passesBuildTag(t *testing.T, root, target string) bool {
	t.Helper()
	for _, line := range m.commands(t, root, target) {
		if strings.Contains(line, "-tags=") || strings.Contains(line, "-tags ") {
			return true
		}
	}
	return false
}

// ciTargets returns the make targets CI runs on an ordinary push. A job carrying
// an `if:` condition is excluded: the scheduled live tiers are real evidence but
// they are not the per-change gate, and a ledger that conflated the two would be
// claiming a nightly job as continuous proof.
func ciTargets(t *testing.T, root string) map[string]bool {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read ci workflow: %v", err)
	}
	targets := map[string]bool{}
	job := ""
	conditional := map[string]bool{}
	pending := map[string][]string{}
	for _, raw := range strings.Split(string(body), "\n") {
		line := strings.TrimRight(raw, " ")
		if match := regexp.MustCompile(`^  ([a-z0-9-]+):\s*$`).FindStringSubmatch(line); match != nil {
			job = match[1]
			continue
		}
		if job == "" {
			continue
		}
		if strings.HasPrefix(line, "    if:") {
			conditional[job] = true
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "run:") {
			command := strings.TrimSpace(strings.TrimPrefix(trimmed, "run:"))
			if strings.HasPrefix(command, "make ") {
				for _, field := range strings.Fields(strings.TrimPrefix(command, "make ")) {
					if strings.Contains(field, "=") {
						continue
					}
					pending[job] = append(pending[job], field)
				}
			}
			// The web job runs Playwright through pnpm rather than make; the
			// make target it corresponds to is web-e2e.
			if strings.Contains(command, "playwright") || strings.Contains(command, "run e2e") {
				pending[job] = append(pending[job], "web-e2e")
			}
		}
	}
	for name, found := range pending {
		if conditional[name] {
			continue
		}
		for _, target := range found {
			targets[target] = true
		}
	}
	return targets
}

// vitestIncludes and playwrightDir mirror the two web suite definitions. They
// are read from the configuration rather than hardcoded, so moving the suite
// moves this rule with it.
func webSuiteConfig(t *testing.T, root string) (includes []string, e2eDir string) {
	t.Helper()
	vitest, err := os.ReadFile(filepath.Join(root, "web", "vitest.config.ts"))
	if err != nil {
		t.Fatalf("read vitest config: %v", err)
	}
	for _, match := range regexp.MustCompile(`'(src/[^']+)'`).FindAllStringSubmatch(string(vitest), -1) {
		if strings.Contains(match[1], "*") {
			includes = append(includes, match[1])
		}
	}
	if len(includes) == 0 {
		t.Fatal("vitest config declares no include globs; the web citation rule cannot resolve anything")
	}
	playwright, err := os.ReadFile(filepath.Join(root, "web", "playwright.config.ts"))
	if err != nil {
		t.Fatalf("read playwright config: %v", err)
	}
	match := regexp.MustCompile(`testDir:\s*'\./([^']+)'`).FindStringSubmatch(string(playwright))
	if match == nil {
		t.Fatal("playwright config declares no testDir")
	}
	return includes, match[1]
}

// sdkTsSuiteConfig mirrors the TypeScript SDK's own vitest suite definition.
//
// It is read from that project's configuration rather than hardcoded, and it is
// read from a DIFFERENT config than the browser's on purpose: the SDK is a
// separate pnpm project, and resolving its citations against web/'s includes
// would report a file as covered by a suite that never runs it.
func sdkTsSuiteConfig(t *testing.T, root string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, "sdk", "ts", "manifest", "vitest.config.ts"))
	if err != nil {
		t.Fatalf("read the TypeScript SDK vitest config: %v", err)
	}
	var includes []string
	for _, match := range regexp.MustCompile(`'([^']*\*[^']*)'`).FindAllStringSubmatch(string(body), -1) {
		includes = append(includes, match[1])
	}
	if len(includes) == 0 {
		t.Fatal("the TypeScript SDK vitest config declares no include globs; the sdk-ts citation rule cannot resolve anything")
	}
	return includes
}

func matchesGlob(t *testing.T, globs []string, rel string) bool {
	t.Helper()
	for _, glob := range globs {
		// The only glob shape vitest uses here is dir/**/*.ext.
		prefix, suffixes, ok := strings.Cut(glob, "**/")
		if !ok {
			continue
		}
		suffix := strings.TrimPrefix(suffixes, "*")
		if strings.HasPrefix(rel, prefix) && strings.HasSuffix(rel, suffix) {
			return true
		}
	}
	return false
}
