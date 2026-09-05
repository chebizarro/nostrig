package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestSLACommandsMapToExactRegistryMethods(t *testing.T) {
	sla := findCommand(t, "sla")
	if child := findSubcommand(sla, "policy-set"); child == nil {
		t.Fatal("sla policy-set is missing")
	}
	if child := findSubcommand(sla, "policy-show"); child == nil {
		t.Fatal("sla policy-show is missing")
	}
	method, ok := taskfabric.MethodNameForCLIOperation("sla-policy-set")
	if !ok || method != "sla/policy-set" {
		t.Fatalf("sla-policy-set resolves to %s ok=%v", method, ok)
	}
	if method, ok := taskfabric.MethodNameForCLIOperation("sla-policy-get"); !ok || method != "sla/policy-get" {
		t.Fatalf("sla-policy-get resolves to %s ok=%v", method, ok)
	}
}
