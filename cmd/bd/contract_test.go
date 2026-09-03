package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The compatibility contract is frozen here: every cataloged command must be
// reachable, and every reachable command must be cataloged. A command that
// exists in only one of the two would be behavior without a contract, or a
// contract without behavior.
func TestCatalogAndRegistrationAgreeExactly(t *testing.T) {
	catalog := bdcompat.Catalog()
	registered := registeredCommandPaths(t)

	for _, spec := range catalog.Specs() {
		if !registered[spec.Name()] {
			t.Errorf("cataloged command %q is not registered", spec.Name())
		}
	}
	for path := range registered {
		if _, ok := catalog.Lookup(strings.Split(path, " ")...); !ok {
			t.Errorf("registered command %q has no catalog disposition", path)
		}
	}
}

// No required command may fall through to Cobra's unknown-command handling.
func TestNoRequiredCommandFallsThroughToCobra(t *testing.T) {
	registered := registeredCommandPaths(t)
	missing := make([]string, 0)
	for _, name := range requiredBDSurface() {
		if !registered[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) != 0 {
		t.Fatalf("required bd commands are not registered: %v", missing)
	}
}

// requiredBDSurface mirrors the frozen surface the workstream committed to.
func requiredBDSurface() []string {
	return []string{
		"create", "show", "list", "search", "count", "update", "claim", "close", "reopen",
		"delete", "restore", "purge", "defer", "undefer", "supersede", "pin", "hook",
		"ready",
		"dep add", "dep remove", "dep tree", "dep cycles",
		"comment add", "comment list", "note",
		"history", "diff", "duplicates", "find-duplicates",
		"remember", "memories", "recall", "forget", "prime",
		"cook", "mol pour", "mol show", "mol bond", "mol distill",
		"stale", "orphans", "lint", "doctor", "stats", "preflight",
		"export", "import", "setup", "onboard",
		"dolt", "squash",
	}
}

// The notification surface is native-only, and the catalog is where that has to
// be true.
//
// The exposure test next door walks the cobra tree; this one asserts the same
// thing one layer up, because the shim is assembled from the catalog: a
// notification spec added there would register a command silently, and the
// compatibility corpus would keep passing because it never asks. Beads has no
// inbox, so there is nothing to be compatible with.
func TestCatalogNamesNoNotificationSurface(t *testing.T) {
	forbidden := []string{"inbox", "notify", "notify-prefs", "notification", "notifications"}
	for _, spec := range bdcompat.Catalog().Specs() {
		name := spec.Name()
		for _, term := range forbidden {
			if name == term || strings.HasPrefix(name, term+" ") {
				t.Errorf("the bd catalog names %q, which has no Beads counterpart", name)
			}
		}
	}
	registered := registeredCommandPaths(t)
	for path := range registered {
		for _, term := range forbidden {
			if path == term || strings.HasPrefix(path, term+" ") {
				t.Errorf("the bd shim registers %q", path)
			}
		}
	}
}

// Every command must declare help text, since bd --help is the contract an
// agent reads first.
func TestEveryRegisteredCommandHasHelp(t *testing.T) {
	root, _ := newRootCmd()
	for _, spec := range bdcompat.Catalog().Specs() {
		if strings.TrimSpace(spec.Summary) == "" {
			t.Errorf("command %q has no summary", spec.Name())
		}
	}
	if root.Short == "" || root.Long == "" {
		t.Error("the root command must describe the compatibility shell")
	}
}

// Served commands must not advertise stub diagnostics and stubs must not
// advertise a backend. This is the single check that keeps the matrix honest.
func TestDispositionsRemainConsistent(t *testing.T) {
	for _, spec := range bdcompat.Catalog().Specs() {
		switch spec.Disposition {
		case bdcompat.DispositionStub:
			if spec.SharedService != "" || spec.ServiceOperation != "" {
				t.Errorf("stub %q claims a backend", spec.Name())
			}
		default:
			if spec.StubDiagnostic != "" || spec.StubRemediation != "" {
				t.Errorf("served command %q carries stub diagnostics", spec.Name())
			}
			if spec.Item == bdcompat.ItemContract {
				t.Errorf("served command %q is still assigned to the contract item", spec.Name())
			}
		}
	}
}

// Every command family must be represented at the top level of help so an
// agent can discover it without knowing the catalog.
func TestHelpListsEveryTopLevelCommand(t *testing.T) {
	result := run(t, "--help")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d", result.exit)
	}
	seen := map[string]bool{}
	for path := range registeredCommandPaths(t) {
		seen[strings.Fields(path)[0]] = true
	}
	for name := range seen {
		if !strings.Contains(result.stdout, "\n  "+name+" ") && !strings.Contains(result.stdout, "\n  "+name+"\t") {
			t.Errorf("top-level command %q is missing from help", name)
		}
	}
}

// No compatibility flag may carry a secret. Signing identity comes from the
// existing signer-reference mechanism only.
func TestNoSecretBearingFlagsAnywhere(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{"secret", "nsec", "private-key", "privkey", "password", "token"}

	var walk func(*cobra.Command)
	walk = func(command *cobra.Command) {
		inspect := func(flag *pflag.Flag) {
			lowered := strings.ToLower(flag.Name)
			for _, word := range forbidden {
				if strings.Contains(lowered, word) {
					t.Errorf("%s must not expose flag --%s", command.CommandPath(), flag.Name)
				}
			}
		}
		command.Flags().VisitAll(inspect)
		command.PersistentFlags().VisitAll(inspect)
		for _, child := range command.Commands() {
			walk(child)
		}
	}
	walk(root)
}
