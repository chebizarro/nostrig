package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"strings"
	"testing"
)

// The rule this file pins (nostrig-g9ir).
//
// Every `manifest` command that has an agent-JSON mode faces the same fork: a
// refusal has to be reported in the envelope AND in the exit status. Reporting
// it in only one of the two is not a smaller bug than reporting it in neither,
// because each signal has real callers -- a script branches on $?, an
// integration parses stdout -- and whichever one is silent lies to its caller.
//
// The concrete defect was `manifest app redirect-validate` writing
// `{"admitted":false,"reason":"app registration is revoked"}` and then exiting
// ZERO, so a caller gating on exit status treated a revoked app's callback URL
// as admitted. The shape that caused it is mechanical and greppable:
//
//	if agentJSON(cmd) {
//	        return writeJSON(w, map[string]any{... "admitted": false ...})  // exit 0
//	}
//	return exitError(exitNotFound, ...)                                     // unreachable in --json
//
// `return writeJSON(...)` yields writeJSON's error, which is nil whenever the
// encode succeeds -- so the JSON branch silently downgrades a refusal to a
// success and the exitError below it becomes text-mode-only. The correct shape
// writes the envelope for its side effect and then returns the coded error:
//
//	if agentJSON(cmd) {
//	        if err := writeJSON(w, envelope); err != nil { return err }
//	}
//	return exitError(code, reason)
//
// This test walks every non-test file in the package and fails on any JSON
// branch that RETURNS a writeJSON whose envelope literal is self-evidently a
// refusal. It keys on the envelope's own words rather than on control flow, so
// it stays quiet on success envelopes (whose verdict is a variable, not a
// literal false) and catches the bug at the point where a refusal is written.
func TestAgentJSONRefusalsNeverExitZero(t *testing.T) {
	// A refusal announces itself in the envelope one of two ways: a verdict
	// key pinned to the literal false, or a bare reason for a failure.
	refusalMarkers := []string{
		`"admitted": false`, `"admitted":false`,
		`"accepted": false`, `"accepted":false`,
		`"valid": false`, `"valid":false`,
		`"found": false`, `"found":false`,
		`"refused": true`, `"refused":true`,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	scanned := 0
	var violations []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", name, parseErr)
		}
		scanned++
		ast.Inspect(file, func(node ast.Node) bool {
			stmt, ok := node.(*ast.IfStmt)
			if !ok || !isAgentJSONGuard(stmt.Cond) {
				return true
			}
			for _, inner := range stmt.Body.List {
				ret, ok := inner.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				call, ok := ret.Results[0].(*ast.CallExpr)
				if !ok || !isIdent(call.Fun, "writeJSON") {
					continue
				}
				rendered := renderNode(t, fset, call)
				for _, marker := range refusalMarkers {
					if !strings.Contains(rendered, marker) {
						continue
					}
					violations = append(violations, fmt.Sprintf(
						"%s returns writeJSON for an envelope containing %s",
						fset.Position(ret.Pos()), marker))
					break
				}
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("the rule scanned no files; it would pass vacuously")
	}
	if len(violations) > 0 {
		t.Fatalf("agent-JSON refusals that exit zero (write the envelope, then return exitError):\n  %s",
			strings.Join(violations, "\n  "))
	}
}

func isAgentJSONGuard(cond ast.Expr) bool {
	call, ok := cond.(*ast.CallExpr)
	return ok && isIdent(call.Fun, "agentJSON")
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func renderNode(t *testing.T, fset *token.FileSet, node ast.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, node); err != nil {
		t.Fatalf("render node: %v", err)
	}
	return buf.String()
}
