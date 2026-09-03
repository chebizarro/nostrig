package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The native command surface is exactly the one the plan named, plus the two
// reads a schedule is useless without. Every command resolves to a registered
// method, because a CLI operation with no method is a command that authorizes
// and then fails with a message about something else.
func TestCycleCommandSurfaceResolvesToRegisteredMethods(t *testing.T) {
	for command, operation := range map[string]string{
		"create":      "cycle-create",
		"update":      "cycle-update",
		"get":         "cycle-get",
		"list":        "cycle-list",
		"close":       "cycle-close",
		"rollover":    "cycle-rollover",
		"add-task":    "cycle-add-task",
		"remove-task": "cycle-remove-task",
	} {
		if _, ok := taskfabric.MethodNameForCLIOperation(operation); !ok {
			t.Errorf("cycle %s has no registry method", command)
		}
	}
	root := newCycleCmd()
	present := map[string]bool{}
	for _, sub := range root.Commands() {
		present[sub.Name()] = true
	}
	for _, name := range []string{
		"validate", "create", "update", "get", "list", "scope", "close", "rollover", "add-task", "remove-task",
	} {
		if !present[name] {
			t.Errorf("cycle %s is not registered on the cycle command", name)
		}
	}
}

// Membership is based on the task's own revision, so the base event is required
// rather than optional: without it two people moving one task into two cycles
// would both succeed.
func TestCycleMembershipCLIRequiresTheTaskBaseRevision(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, _, _, _ := cycleCLIFixture(t, signer)
	coordinate := "30910:" + signer.Public().Hex() + ":cycle:x:y"

	for _, command := range []string{"add-task", "remove-task"} {
		output, err := runWorkflowCLI("cycle", command, coordinate, "task-1", "--json",
			"--repo-addr", repository)
		if commandErrorExitCode(err) != exitUsage {
			t.Fatalf("%s err=%v code=%d output=%s", command, err, commandErrorExitCode(err), output)
		}
		if !strings.Contains(output+errorText(err), "base-event-id") {
			t.Fatalf("%s output=%s err=%v", command, output, err)
		}
	}
}

// A rollover names the successor it creates. Without it there is nowhere for the
// unfinished work to go, and the command would have to invent a cycle nobody
// asked for.
func TestCycleRolloverCLIRequiresASuccessor(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, _, _, _ := cycleCLIFixture(t, signer)
	coordinate := "30910:" + signer.Public().Hex() + ":cycle:x:y"
	output, err := runWorkflowCLI("cycle", "rollover", coordinate, "--json", "--repo-addr", repository)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "successor-id") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// Close and rollover derive their facts from the local index, so a workspace
// with no index says so rather than signing a velocity record over nothing.
func TestCycleCloseCLIRefusesWithoutAnIndex(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, _, _, _ := cycleCLIFixture(t, signer)
	coordinate := "30910:" + signer.Public().Hex() + ":cycle:x:y"
	output, err := runWorkflowCLI("cycle", "close", coordinate, "--json",
		"--repo-addr", repository, "--index-db", t.TempDir()+"/missing.db")
	if err == nil {
		t.Fatalf("a close was signed with no index: %s", output)
	}
	if code := commandErrorExitCode(err); code != exitIncomplete && code != exitUsage {
		t.Fatalf("code=%d err=%v output=%s", code, err, output)
	}
}
