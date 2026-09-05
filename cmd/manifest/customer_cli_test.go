package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

func TestCustomerCommandsMapToExactRegistryMethods(t *testing.T) {
	customer := findCommand(t, "customer")
	operations := map[string]string{
		"create":  "customer-create",
		"update":  "customer-update",
		"archive": "customer-archive",
		"link":    "customer-link-request",
		"unlink":  "customer-unlink-request",
	}
	for command, operation := range operations {
		child := findSubcommand(customer, command)
		if child == nil {
			t.Fatalf("customer %s is missing", command)
		}
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok {
			t.Fatalf("operation %s is not registered", operation)
		}
		want := "customer/" + command
		if command == "link" {
			want = "customer/link-request"
		}
		if command == "unlink" {
			want = "customer/unlink-request"
		}
		if method != want {
			t.Fatalf("%s resolves to %s want %s", operation, method, want)
		}
	}
	for _, command := range []string{"list", "get", "report"} {
		if findSubcommand(customer, command) == nil {
			t.Fatalf("customer %s is missing", command)
		}
	}
}

func findSubcommand(parent *cobra.Command, name string) *cobra.Command {
	for _, command := range parent.Commands() {
		if command.Name() == name {
			return command
		}
	}
	return nil
}
