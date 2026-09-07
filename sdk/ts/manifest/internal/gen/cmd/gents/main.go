// Command gents regenerates the TypeScript SDK's typed contract from the
// published v1 API artifacts.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/chebizarro/nostrig/sdk/ts/manifest/internal/gen"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "gents: %v\n", err)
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
	return os.WriteFile(filepath.Join(root, "src", "contract.gen.ts"), source, 0o644)
}
