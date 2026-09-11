package teampolicy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// authorityCheckLedger is the audit required by nostrig-sx5v, written down
// rather than described: every shipped construction of a PermissionRequest, and
// which of the two authorization questions it asks.
//
// INGEST (historical) -- the coordination indexer authorizer. Every entry here
// takes an indexer.AuthorizedEvent and passes that event's own CreatedAt. The
// event already happened and is being folded into a projection; the question is
// whether its signer was authorized at the instant it signed, and the reader's
// wall clock is not evidence about that. A reader that only started today must
// reach the same answer the origin workspace reached.
//
// DISPATCH (live) -- everything else. Each of these is a request to act or to
// read NOW, made by a caller whose identity was just verified, and each passes
// either the resolver's own wall clock or the instant of a request being
// served. The skew window and the still-live-now requirement are the replay
// defence and are applied in full.
//
// Two entries deserve their reasoning stated because the reading is not
// mechanical:
//
//   - internal/coordination/intake_visibility.go is in the coordination package
//     with the ingest sites, but ResolveIntakeReadRule is not an ingest: it
//     answers "what may this authenticated caller see" for a read being served,
//     so it is live. Answering it historically would let a principal whose
//     triager grant has lapsed keep reading quarantines by naming an old
//     instant.
//
//   - cmd/manifest/grant_cli.go (`grant check --at`) and the `grant/check`
//     method in internal/taskfabric/team_policy_query.go take an operator-chosen
//     instant, which reads like a historical question. They are deliberately
//     live: the tool predicts a dispatch, so it must answer with the dispatch
//     rules, including refusing an `--at` outside the skew window exactly as the
//     command it predicts would be refused. Exposing the historical question
//     would be a second, differently-answered method rather than a flag, and is
//     left for a follow-up rather than smuggled in here. Safer answer chosen.
//
// A file that constructs a PermissionRequest and is not in this table fails the
// audit. That is the point: a new authorization call site is a decision about
// which guarantee applies, and it may not be made silently.
var authorityCheckLedger = map[string]AuthorityCheckKind{
	// --- ingest: signed history, judged at its own instant ------------------
	"internal/coordination/conversation.go":  AuthorityCheckIngestHistorical,
	"internal/coordination/customer.go":      AuthorityCheckIngestHistorical,
	"internal/coordination/cycle.go":         AuthorityCheckIngestHistorical,
	"internal/coordination/dashboard.go":     AuthorityCheckIngestHistorical,
	"internal/coordination/intake.go":        AuthorityCheckIngestHistorical,
	"internal/coordination/notification.go":  AuthorityCheckIngestHistorical,
	"internal/coordination/project.go":       AuthorityCheckIngestHistorical,
	"internal/coordination/routing_rules.go": AuthorityCheckIngestHistorical,
	"internal/coordination/saved_view.go":    AuthorityCheckIngestHistorical,
	"internal/coordination/sla_policy.go":    AuthorityCheckIngestHistorical,
	"internal/coordination/team_policy.go":   AuthorityCheckIngestHistorical,
	"internal/coordination/template.go":      AuthorityCheckIngestHistorical,
	"internal/coordination/workflow.go":      AuthorityCheckIngestHistorical,
	// read_ingest.go: ingest — it answers whether a signer was authorized to
	// read the source event at the instant that event was created; the
	// reader's current clock is not evidence about the past.
	"internal/notificationauthority/read_ingest.go": AuthorityCheckIngestHistorical,

	// --- dispatch: a fresh request to act or read, judged against the clock --
	"internal/coordination/intake_visibility.go": AuthorityCheckDispatchLive,
	"internal/taskfabric/app_install.go":         AuthorityCheckDispatchLive,
	"internal/taskfabric/dashboard_query.go":     AuthorityCheckDispatchLive,
	"internal/taskfabric/intake_query.go":        AuthorityCheckDispatchLive,
	"internal/taskfabric/saved_view_query.go":    AuthorityCheckDispatchLive,
	"internal/taskfabric/signed_authz.go":        AuthorityCheckDispatchLive,
	"internal/taskfabric/team_policy_query.go":   AuthorityCheckDispatchLive,
	"cmd/manifest/automation_planning.go":        AuthorityCheckDispatchLive,
	"cmd/manifest/grant_cli.go":                  AuthorityCheckDispatchLive,
	// authority.go: dispatch — it resolves current read authority and root
	// mappings against the live clock, applying skew-window replay defence.
	"internal/notificationauthority/authority.go": AuthorityCheckDispatchLive,
	// notify_daemon.go: dispatch — the notification daemon verifies at
	// startup that the signer is currently authorized to deliver
	// notifications; a revoked or lapsed grant must be refused now.
	"cmd/manifest/notify_daemon.go": AuthorityCheckDispatchLive,
}

// TestEveryPermissionRequestNamesItsAuthorityCheck reads the tree rather than
// trusting it. The resolver already fails closed on an unnamed kind, but a
// site that fails closed at runtime is a site that is broken in production; the
// audit is what keeps the choice visible at the point it is written.
//
// Its limits are worth stating, because a tripwire that is trusted for more
// than it proves is worse than none. It reads syntax, not types: it can see the
// kind a composite literal names, and it refuses a `req.Check = k` assignment
// outright rather than pretend to classify one. It cannot follow a kind through
// a variable or a helper. The behavioural guarantees live elsewhere -- the
// resolver's fail-closed default, the tests in authority_check_test.go, and the
// daily journey's two readers a decade apart deriving one digest -- and this
// test is the cheap thing that keeps the ledger honest between them.
func TestEveryPermissionRequestNamesItsAuthorityCheck(t *testing.T) {
	root := moduleRoot(t)
	found := map[string]AuthorityCheckKind{}

	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "vendor", "dist", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		fileSet := token.NewFileSet()
		parsed, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, line := range checkAssignmentLines(fileSet, parsed) {
			t.Errorf("%s:%d assigns PermissionRequest.Check outside a composite literal. "+
				"The audit reads syntax, so a kind reached this way is unauditable; "+
				"name the kind in the literal that constructs the request.", relative, line)
		}
		for _, literal := range permissionRequestLiterals(parsed) {
			kind, ok := literalCheckKind(literal)
			if !ok {
				t.Errorf("%s:%d constructs a PermissionRequest without naming an authority check kind",
					relative, fileSet.Position(literal.Lbrace).Line)
				continue
			}
			if expected, listed := authorityCheckLedger[relative]; listed && kind != expected {
				t.Errorf("%s:%d asks %q; the audit records this file as %q. "+
					"Either the site is wrong or the audit is stale -- decide, do not silence.",
					relative, fileSet.Position(literal.Lbrace).Line, kind, expected)
			}
			found[relative] = kind
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, file := range sortedKeys(found) {
		if _, listed := authorityCheckLedger[file]; !listed {
			t.Errorf("%s constructs a PermissionRequest but is not in the authority-check audit. "+
				"Add it, and say in the comment why it is ingest or dispatch.", file)
		}
	}
	for _, file := range sortedKeys(authorityCheckLedger) {
		if _, still := found[file]; !still {
			t.Errorf("the authority-check audit lists %s, which no longer constructs a "+
				"PermissionRequest. Remove the stale entry.", file)
		}
	}
}

// permissionRequestLiterals collects composite literals of teampolicy's
// PermissionRequest, including the untyped elements of a slice or map of them.
func permissionRequestLiterals(file *ast.File) []*ast.CompositeLit {
	var literals []*ast.CompositeLit
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if isPermissionRequestType(literal.Type) {
			literals = append(literals, literal)
			return true
		}
		// `[]PermissionRequest{{...}}` and `map[string]PermissionRequest{"a": {...}}`
		// write their elements with no type of their own.
		var element ast.Expr
		switch container := literal.Type.(type) {
		case *ast.ArrayType:
			element = container.Elt
		case *ast.MapType:
			element = container.Value
		default:
			return true
		}
		if !isPermissionRequestType(element) {
			return true
		}
		for _, elt := range literal.Elts {
			if pair, ok := elt.(*ast.KeyValueExpr); ok {
				elt = pair.Value
			}
			if inner, ok := elt.(*ast.CompositeLit); ok && inner.Type == nil {
				literals = append(literals, inner)
			}
		}
		return true
	})
	return literals
}

// checkAssignmentLines finds `something.Check = ...` in shipped code. There are
// none today, and the audit refuses the first one rather than silently losing
// sight of it.
func checkAssignmentLines(fileSet *token.FileSet, file *ast.File) []int {
	var lines []int
	ast.Inspect(file, func(node ast.Node) bool {
		assignment, ok := node.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, target := range assignment.Lhs {
			selector, ok := target.(*ast.SelectorExpr)
			if ok && selector.Sel.Name == "Check" {
				lines = append(lines, fileSet.Position(selector.Pos()).Line)
			}
		}
		return true
	})
	return lines
}

func isPermissionRequestType(expr ast.Expr) bool {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name == "PermissionRequest"
	case *ast.SelectorExpr:
		pkg, ok := typed.X.(*ast.Ident)
		return ok && pkg.Name == "teampolicy" && typed.Sel.Name == "PermissionRequest"
	}
	return false
}

func literalCheckKind(literal *ast.CompositeLit) (AuthorityCheckKind, bool) {
	for _, elt := range literal.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := pair.Key.(*ast.Ident)
		if !ok || key.Name != "Check" {
			continue
		}
		name := ""
		switch value := pair.Value.(type) {
		case *ast.Ident:
			name = value.Name
		case *ast.SelectorExpr:
			name = value.Sel.Name
		}
		switch name {
		case "AuthorityCheckIngestHistorical":
			return AuthorityCheckIngestHistorical, true
		case "AuthorityCheckDispatchLive":
			return AuthorityCheckDispatchLive, true
		}
		return "", false
	}
	return "", false
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no go.mod above the test's working directory")
		}
		directory = parent
	}
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
