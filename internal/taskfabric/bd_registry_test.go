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

// Every compatibility mutation must resolve to a descriptor that actually
// declares a mutation. A read-only method reached through a mutation command
// would silently do nothing while reporting success.
func TestBDCatalogMutationsResolveToMutatingDescriptors(t *testing.T) {
	descriptors := make(map[string]taskfabric.MethodDescriptor)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		descriptors[descriptor.Name] = descriptor
	}
	// Some cataloged operations legitimately declare no mutation: memory reads
	// are authorized queries rather than local index reads, and the import plan
	// phase is a dry run whose apply phase carries the mutation.
	nonMutating := map[string]bool{
		"memory-list": true, "memory-recall": true, "memory-prime": true,
		"beads-import-plan": true, "beads-revert-plan": true,
	}
	for _, spec := range bdcompat.Catalog().Specs() {
		for _, operation := range strings.Split(spec.ServiceOperation, "|") {
			if strings.TrimSpace(operation) == "" {
				continue
			}
			method, ok := taskfabric.MethodNameForCLIOperation(operation)
			if !ok {
				t.Errorf("command %q references unregistered operation %q", spec.Name(), operation)
				continue
			}
			descriptor, ok := descriptors[method]
			if !ok {
				t.Errorf("operation %q resolved to unknown method %q", operation, method)
				continue
			}
			if nonMutating[operation] {
				continue
			}
			if descriptor.Mutation == "" {
				t.Errorf("command %q uses operation %q whose method %q declares no mutation",
					spec.Name(), operation, method)
			}
		}
	}
}

// The bd surface must never address a method the native CLI does not expose.
func TestBDCatalogUsesOnlyCLIExposedOperations(t *testing.T) {
	exposed := make(map[string]bool)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.CLIOperation != "" {
			exposed[descriptor.CLIOperation] = true
		}
	}
	for _, operation := range bdcompat.Catalog().MutationOperations() {
		if !exposed[operation] {
			t.Errorf("bd catalog uses %q, which is not a CLI-exposed operation", operation)
		}
	}
}

// Lifecycle pairs must both resolve, so `--off` can never silently fall back to
// the positive operation.
func TestBDLifecyclePairsBothResolve(t *testing.T) {
	pairs := map[string][2]string{
		"pin":  {"task-pin", "task-unpin"},
		"hook": {"task-hook", "task-unhook"},
	}
	for name, pair := range pairs {
		spec, ok := bdcompat.Catalog().Lookup(name)
		if !ok {
			t.Fatalf("%s must be cataloged", name)
		}
		operations := strings.Split(spec.ServiceOperation, "|")
		if len(operations) != 2 || operations[0] != pair[0] || operations[1] != pair[1] {
			t.Errorf("%s declares %v, want %v", name, operations, pair)
		}
		for _, operation := range operations {
			if _, ok := taskfabric.MethodNameForCLIOperation(operation); !ok {
				t.Errorf("%s operation %q does not resolve", name, operation)
			}
		}
	}
}
