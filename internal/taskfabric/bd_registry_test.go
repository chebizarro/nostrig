package taskfabric_test

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The compatibility shell must never invent a mutation path. Every operation
// the bd catalog claims has to resolve through the landed unified method
// registry, exactly as the native manifest command does.
func TestBDCatalogMutationsResolveThroughTheMethodRegistry(t *testing.T) {
	operations := bdcompat.Catalog().MutationOperations()
	if len(operations) == 0 {
		t.Fatal("expected the bd catalog to declare mutation operations")
	}
	for _, operation := range operations {
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok {
			t.Errorf("bd catalog references unregistered CLI operation %q", operation)
			continue
		}
		if strings.TrimSpace(method) == "" {
			t.Errorf("CLI operation %q resolved to an empty method name", operation)
		}
	}
}

// A coordinated claim must be the registry's task/claim method, not a local
// state edit dressed up as an update.
func TestBDClaimUsesTheCoordinatedClaimMethod(t *testing.T) {
	spec, ok := bdcompat.Catalog().Lookup("claim")
	if !ok {
		t.Fatal("claim must be cataloged")
	}
	if spec.ServiceOperation != "task-claim" {
		t.Fatalf("claim service operation = %q, want task-claim", spec.ServiceOperation)
	}
	method, ok := taskfabric.MethodNameForCLIOperation(spec.ServiceOperation)
	if !ok || method != "task/claim" {
		t.Fatalf("task-claim resolved to %q (ok=%v), want task/claim", method, ok)
	}
}

// Stubs must not smuggle a backend in through the registry.
func TestBDStubsDeclareNoMethodOperation(t *testing.T) {
	for _, spec := range bdcompat.Catalog().Stubs() {
		if spec.ServiceOperation != "" {
			t.Errorf("stub %q must not declare a service operation, got %q", spec.Name(), spec.ServiceOperation)
		}
	}
}
