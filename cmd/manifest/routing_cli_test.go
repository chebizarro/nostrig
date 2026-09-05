package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestRoutingCommandsMapToExactRegistryMethods(t *testing.T) {
	routing := findCommand(t, "routing")
	for _, name := range []string{"rules-set", "rules-show", "test"} {
		if findSubcommand(routing, name) == nil {
			t.Fatalf("routing %s is missing", name)
		}
	}
	if method, ok := taskfabric.MethodNameForCLIOperation("routing-rules-set"); !ok || method != "routing/rules-set" {
		t.Fatalf("routing-rules-set resolves to %s ok=%v", method, ok)
	}
	if method, ok := taskfabric.MethodNameForCLIOperation("routing-rules-get"); !ok || method != "routing/rules-get" {
		t.Fatalf("routing-rules-get resolves to %s ok=%v", method, ok)
	}
	if method, ok := taskfabric.MethodNameForCLIOperation("triage-route"); !ok || method != "triage/route" {
		t.Fatalf("triage-route resolves to %s ok=%v", method, ok)
	}
}
