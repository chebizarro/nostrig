package main

import (
	"testing"

	"github.com/chebizarro/nostrig/sdk/go/manifest/examples/internal/demo"
)

// The example runs end to end against a hermetic stand-in for manifest-api.
//
// It is RUN rather than merely compiled: a program that compiles and panics on
// its first call is not an example of anything. What is exercised is the real
// path -- fast-fail scope check, NIP-98 header, request, and the SDK's
// classification of the reply.
func TestExampleRunsAgainstAHermeticService(t *testing.T) {
	service := demo.NewHermeticService()
	defer service.Close()
	if err := Run(demo.ExampleArgs(service.URL+"/graphql", "--task", "task-1")); err != nil {
		t.Fatalf("the example failed: %v", err)
	}
}

// An example that cannot reach a coordinator says so rather than panicking or
// silently doing nothing.
func TestExampleRefusesIncompleteConfiguration(t *testing.T) {
	t.Setenv("MANIFEST_REPO_ADDR", "")
	t.Setenv("MANIFEST_INSTALLATION_GRANT", "")
	if err := Run(nil); err == nil {
		t.Fatal("the example ran with no repository or grant")
	}
}
