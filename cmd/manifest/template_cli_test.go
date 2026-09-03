package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The four verbs the workstream names are present, and the two that publish
// both resolve to the one registered method that serves them.
//
// create and update are deliberately one method: they differ only in whether an
// expected revision is required, which is a property of the command rather than
// of the capability. Two method names would be two grant scopes for one ability.
func TestTemplateCommandsMapToRegisteredMethods(t *testing.T) {
	template := findCommand(t, "template")
	present := map[string]bool{}
	for _, child := range template.Commands() {
		present[child.Name()] = true
	}
	for _, verb := range []string{"create", "update", "get", "list"} {
		if !present[verb] {
			t.Fatalf("manifest template %s is missing", verb)
		}
	}
	method, ok := taskfabric.MethodNameForCLIOperation("template-publish")
	if !ok || method != "template/publish" {
		t.Fatalf("template-publish resolves to %q (ok=%t)", method, ok)
	}
}

// An exact pin is all-or-nothing on both surfaces. A coordinate alone would
// resolve to whatever is current, which is the substitution the pin exists to
// forbid, so the CLI refuses it before anything is signed.
func TestTaskCreateRequiresBothHalvesOfATemplatePin(t *testing.T) {
	for _, flags := range []map[string]string{
		{"task-id": "t-1", "template": "30910:x:template:y:z"},
		{"task-id": "t-1", "template-event-id": strings.Repeat("a", 64)},
	} {
		err := runCommandFlags(t, flags, "task", "create")
		if err == nil || !strings.Contains(err.Error(), "--template and --template-event-id") {
			t.Fatalf("flags %v: err=%v", flags, err)
		}
	}
}

// runCommandFlags invokes one leaf command's own RunE with the given flags.
// Cobra's Execute always re-enters from the root, which would render help
// instead of exercising the command under test.
func runCommandFlags(t *testing.T, flags map[string]string, path ...string) error {
	t.Helper()
	cmd := findCommand(t, path...)
	for name, value := range flags {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatalf("set --%s: %v", name, err)
		}
	}
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	return cmd.RunE(cmd, nil)
}

// A title is required unless a template supplies one. The rule is stated once,
// in the handler; the CLI mirrors it so a caller learns before signing.
func TestTaskCreateTitleIsConditionalOnATemplate(t *testing.T) {
	err := runCommandFlags(t, map[string]string{"task-id": "t-1"}, "task", "create")
	if err == nil || !strings.Contains(err.Error(), "--title is required") {
		t.Fatalf("err=%v", err)
	}
}

// Recurrence has no method of its own, and that is the point: every occurrence
// it produces is an ordinary task/create. A `recurrence-*` CLI operation would
// mean a method existed to serve it.
func TestRecurrenceRunHasNoMethodOfItsOwn(t *testing.T) {
	if _, ok := taskfabric.MethodNameForCLIOperation("recurrence-run"); ok {
		t.Fatal("recurrence-run resolves to a registry method; recurrence terminates in ordinary task/create")
	}
	run := findCommand(t, "recurrence", "run")
	if run.Flags().Lookup("at") == nil {
		t.Fatal("recurrence run must take an explicit evaluation instant")
	}
	// The instant is required rather than defaulted to now. A run that read a
	// clock could not be replayed, and replay is the whole convergence story.
	if err := runCommandFlags(t, nil, "recurrence", "run"); err == nil || !strings.Contains(err.Error(), "--at") {
		t.Fatalf("err=%v", err)
	}
}
