// Command gencontract regenerates the SDK's typed contract from the published
// v1 API artifacts.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/chebizarro/nostrig/sdk/go/manifest/internal/gen"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "gencontract: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	manifestJSON, err := os.ReadFile(filepath.Join(root, "contract", "method-manifest.json"))
	if err != nil {
		return err
	}
	contractJSON, err := os.ReadFile(filepath.Join(root, "contract", "schema-contract.json"))
	if err != nil {
		return err
	}
	source, err := gen.Render(manifestJSON, contractJSON)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "contract_gen.go"), source, 0o644)
}
