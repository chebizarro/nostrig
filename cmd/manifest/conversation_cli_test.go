package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestConversationCommandsMapToExactRegistryMethods(t *testing.T) {
	conversation := findCommand(t, "conversation")
	operations := map[string]string{
		"origins-set": "conversation-origins-set",
		"link":        "conversation-link",
		"unlink":      "conversation-unlink",
		"list":        "conversation-list",
	}
	for command, operation := range operations {
		child := findSubcommand(conversation, command)
		if child == nil {
			t.Fatalf("conversation %s is missing", command)
		}
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok {
			t.Fatalf("operation %s is not registered", operation)
		}
		if want := "conversation/" + command; method != want {
			t.Fatalf("%s resolves to %s want %s", operation, method, want)
		}
	}
}
