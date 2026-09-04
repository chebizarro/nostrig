package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

// findCommand walks the tree for one command path.
func findCommand(t *testing.T, path ...string) *cobra.Command {
	t.Helper()
	current := newRootCmd()
	for _, name := range path {
		var next *cobra.Command
		for _, child := range current.Commands() {
			if child.Name() == name {
				next = child
				break
			}
		}
		if next == nil {
			t.Fatalf("command %q not found under %q", name, current.Name())
		}
		current = next
	}
	return current
}

// Every decision verb the brief names is present, and each maps to a registered
// method whose operation it agrees with. A verb without a method behind it is
// the nostrig-xuf defect from the client end.
func TestTriageCommandsMapToRegisteredMethods(t *testing.T) {
	triage := findCommand(t, "triage")
	verbs := map[string]protocol.OperationName{
		"accept":  protocol.OpTriageAccept,
		"decline": protocol.OpTriageDecline,
		"merge":   protocol.OpTriageMerge,
		"snooze":  protocol.OpTriageSnooze,
		"route":   protocol.OpTriageRoute,
	}
	seen := map[string]bool{}
	for _, child := range triage.Commands() {
		seen[child.Name()] = true
	}
	for verb, op := range verbs {
		if !seen[verb] {
			t.Fatalf("manifest triage %s is missing", verb)
		}
		method, ok := taskfabric.MethodNameForCLIOperation("triage-" + verb)
		if !ok {
			t.Fatalf("CLI operation triage-%s resolves to no registry method", verb)
		}
		if method != string(op) {
			t.Fatalf("triage-%s resolves to %q, want %q", verb, method, op)
		}
	}
	// Moderation is frozen in the protocol vocabulary and has no command, so it
	// must have no method either: a registered name with nothing behind it is
	// exactly the defect the registry discipline exists to prevent.
	if seen["admission-set"] {
		t.Fatal("an admission-set command exists but nothing prepares one")
	}
	if _, ok := taskfabric.MethodNameForCLIOperation("triage-admission-set"); ok {
		t.Fatal("triage/admission-set is registered with no command behind it")
	}
	if seen["withdraw"] {
		t.Fatal("requester withdrawal was exposed as a role-gated triage command")
	}
	withdraw := findCommand(t, "intake", "withdraw")
	if withdraw.Flags().Lookup("allow-incomplete") != nil {
		t.Fatal("requester withdrawal can sign against incomplete evidence")
	}
	for _, operation := range []string{"triage-withdraw", "intake-withdraw"} {
		if _, ok := taskfabric.MethodNameForCLIOperation(operation); ok {
			t.Fatalf("%s unexpectedly maps to a coordinated registry method", operation)
		}
	}
}

// The read commands are service reads, not local index reads: what a caller may
// see of a quarantine is decided against their authenticated key, and only the
// service has one.
func TestIntakeReadCommandsAreServiceReads(t *testing.T) {
	for _, verb := range []string{"list", "show"} {
		command := findCommand(t, "intake", verb)
		method, ok := taskfabric.MethodNameForCLIOperation("intake-" + verb)
		if !ok {
			t.Fatalf("CLI operation intake-%s resolves to no registry method", verb)
		}
		if method != "intake/"+verb {
			t.Fatalf("intake-%s resolves to %q", verb, method)
		}
		if command.Flags().Lookup("allow-incomplete") == nil {
			t.Fatalf("manifest intake %s cannot accept qualified evidence", verb)
		}
		// A local index flag would make this a read of whatever the machine
		// holds, under a name that promises otherwise.
		if command.Flags().Lookup("index-db") != nil {
			t.Fatalf("manifest intake %s reads a local index instead of the service", verb)
		}
	}
	list := findCommand(t, "intake", "list")
	if list.Flags().Lookup("disposition") == nil {
		t.Fatal("manifest intake list cannot ask for quarantined rows")
	}
}

// A decision refuses to be built without the reason code a report counts.
func TestTriageDecisionCommandsRequireAReason(t *testing.T) {
	for _, verb := range []string{"decline", "merge", "snooze", "route"} {
		command := findCommand(t, "triage", verb)
		if command.Flags().Lookup("reason") == nil {
			t.Fatalf("manifest triage %s has no --reason", verb)
		}
		usage := command.Flags().Lookup("reason").Usage
		// The help text is generated from the protocol table, so a vocabulary
		// change cannot leave it describing a code the contract refuses.
		switch verb {
		case "decline":
			if !strings.Contains(usage, string(protocol.IntakeReasonOutOfScope)) {
				t.Fatalf("decline reason help = %q", usage)
			}
			if strings.Contains(usage, string(protocol.IntakeReasonActionable)) {
				t.Fatalf("decline offers a reason the contract refuses: %q", usage)
			}
		case "route":
			if !strings.Contains(usage, string(protocol.IntakeReasonOwnedElsewhere)) {
				t.Fatalf("route reason help = %q", usage)
			}
		}
	}
	// Merge names one survivor, and the two kinds are different flags because
	// an intake coordinate and a task identifier validate differently.
	merge := findCommand(t, "triage", "merge")
	if merge.Flags().Lookup("into-intake") == nil || merge.Flags().Lookup("into-task") == nil {
		t.Fatal("manifest triage merge cannot name a survivor")
	}
	// Accept creates a task, so it takes the creation inputs the ordinary
	// creation path needs -- including the client-minted canonical ID.
	accept := findCommand(t, "triage", "accept")
	for _, flag := range []string{"task-id", "title", "queue"} {
		if accept.Flags().Lookup(flag) == nil {
			t.Fatalf("manifest triage accept has no --%s", flag)
		}
	}
}

func TestParseTriageInstantAcceptsBothForms(t *testing.T) {
	unix, err := parseTriageInstant("1700000000")
	if err != nil || unix != 1_700_000_000 {
		t.Fatalf("unix = %d err = %v", unix, err)
	}
	rfc, err := parseTriageInstant("2023-11-14T22:13:20Z")
	if err != nil || rfc != 1_700_000_000 {
		t.Fatalf("rfc3339 = %d err = %v", rfc, err)
	}
	if _, err := parseTriageInstant(""); err == nil {
		t.Fatal("an empty snooze horizon was accepted")
	}
	if _, err := parseTriageInstant("next tuesday"); err == nil {
		t.Fatal("an unparseable instant was accepted")
	}
}
