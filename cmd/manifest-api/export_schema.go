package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	graphqlapi "github.com/chebizarro/nostrig/internal/api/graphql"
)

// PublishedSchemaDir is the versioned path the published v1 contract lives at.
// It is versioned in the path rather than in a filename suffix so a v2 contract
// is a new directory beside this one, never an edit to it.
const PublishedSchemaDir = "docs/api/v1"

// Published artifact names. Three files, because a client generator, a human
// reader, and a scope-planning integration want three different things and
// deriving any of them from another loses information.
const (
	PublishedSDLFile           = "schema.graphql"
	PublishedIntrospectionFile = "introspection.json"
	PublishedManifestFile      = "method-manifest.json"
	PublishedContractFile      = "schema-contract.json"
)

// exportFormats is the closed vocabulary. An unknown format is refused by name
// with every accepted one listed.
var exportFormats = []string{"sdl", "json", "catalog-manifest", "contract"}

// runExportSchema writes one machine-readable view of the published contract.
//
// It reads nothing but this binary: no index, no relay, no signer. Publishing a
// contract must not require a running deployment, or the contract would be a
// property of an environment rather than of a release.
func runExportSchema(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("manifest-api export-schema", flag.ContinueOnError)
	format := flags.String("format", "sdl", "one of "+strings.Join(exportFormats, ", "))
	output := flags.String("output", "", "write to this file instead of stdout")
	all := flags.String("write-all", "", "write every artifact into this directory (use "+PublishedSchemaDir+" to refresh the published contract)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if directory := strings.TrimSpace(*all); directory != "" {
		return writeAllSchemaArtifacts(directory, stdout)
	}
	body, err := schemaArtifact(strings.TrimSpace(*format))
	if err != nil {
		return err
	}
	if path := strings.TrimSpace(*output); path != "" {
		return writeArtifact(path, body)
	}
	_, err = stdout.Write(body)
	return err
}

// schemaArtifact renders one named artifact.
func schemaArtifact(format string) ([]byte, error) {
	switch format {
	case "sdl":
		// The document verbatim: the same bytes the server compiles, so a
		// generated client and this service can never disagree about it.
		return []byte(graphqlapi.SchemaSource()), nil
	case "json":
		raw, err := graphqlapi.SchemaIntrospection()
		if err != nil {
			return nil, err
		}
		// Wrapped in the standard response envelope, which is the shape every
		// client generator expects an introspection dump in.
		var document json.RawMessage = raw
		return marshalArtifact(struct {
			Data json.RawMessage `json:"data"`
		}{Data: document})
	case "catalog-manifest":
		return marshalArtifact(graphqlapi.MethodManifest())
	case "contract":
		contract, err := graphqlapi.SchemaContract()
		if err != nil {
			return nil, err
		}
		return marshalArtifact(contract)
	default:
		return nil, fmt.Errorf("unknown format %q: use one of %s", format, strings.Join(exportFormats, ", "))
	}
}

// PublishedSchemaArtifacts returns every published artifact keyed by filename,
// so the exporter and the test that proves the checked-in files are current
// read one definition.
func PublishedSchemaArtifacts() (map[string][]byte, error) {
	artifacts := map[string][]byte{}
	for name, format := range map[string]string{
		PublishedSDLFile:           "sdl",
		PublishedIntrospectionFile: "json",
		PublishedManifestFile:      "catalog-manifest",
		PublishedContractFile:      "contract",
	} {
		body, err := schemaArtifact(format)
		if err != nil {
			return nil, err
		}
		artifacts[name] = body
	}
	return artifacts, nil
}

func writeAllSchemaArtifacts(directory string, stdout io.Writer) error {
	artifacts, err := PublishedSchemaArtifacts()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		path := filepath.Join(directory, name)
		if err := writeArtifact(path, artifacts[name]); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "wrote %s\n", path)
	}
	return nil
}

func writeArtifact(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

// marshalArtifact renders stable, diffable JSON. Indentation and the trailing
// newline are part of the artifact: a published file that reformatted between
// releases would show a diff nobody made.
func marshalArtifact(value any) ([]byte, error) {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
