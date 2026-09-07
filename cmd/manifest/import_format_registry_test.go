package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/importinterchange"
)

// TestEveryAdvertisedImportFormatIsServed keeps the CLI's advertised format
// list and the decoder dispatch from drifting apart.
//
// The list a user reads in --help, the switch that routes a file, and
// importinterchange.DecodeVendor are three separate spellings of one fact.
// Adding a vendor to the decoder and forgetting the CLI leaves the format
// unreachable; adding it to the CLI and forgetting the decoder leaves --help
// promising a format that refuses every file. Neither is caught by compiling.
func TestEveryAdvertisedImportFormatIsServed(t *testing.T) {
	advertised := advertisedImportFormats(t)
	if len(advertised) == 0 {
		t.Fatal("the --format flag advertises nothing, so this test proves nothing")
	}
	for _, format := range advertised {
		switch format {
		case "interchange", "csv":
			// Canonical formats are decoded directly, not through the vendor
			// dispatch.
			continue
		}
		// An unsupported format is refused by name before any file is read, so
		// that exact refusal is what distinguishes "not served" from "served
		// and rejected this empty input".
		_, err := importinterchange.DecodeVendor(format, strings.NewReader(`{}`), "probe", importinterchange.Mapping{Schema: importinterchange.MappingSchema})
		if err != nil && strings.Contains(err.Error(), "unsupported vendor import format") {
			t.Errorf("--format advertises %q, but DecodeVendor does not serve it", format)
		}
	}
	for _, format := range []string{"linear-csv", "linear-json", "jira-json", "asana-json", "shortcut-json"} {
		if !contains(advertised, format) {
			t.Errorf("DecodeVendor serves %q, but the CLI does not advertise it", format)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// advertisedImportFormats reads the format names out of the real command's own
// flag usage, so the test is bound to what a user is actually told.
func advertisedImportFormats(t *testing.T) []string {
	t.Helper()
	root := newRootCmd()
	for _, group := range root.Commands() {
		if group.Name() != "import" {
			continue
		}
		for _, sub := range group.Commands() {
			if sub.Name() != "file" {
				continue
			}
			flag := sub.Flags().Lookup("format")
			if flag == nil {
				t.Fatal("the import file command has no --format flag")
			}
			usage := flag.Usage
			idx := strings.Index(usage, ":")
			if idx < 0 {
				t.Fatalf("--format usage does not list formats: %q", usage)
			}
			var out []string
			for _, token := range strings.Split(strings.ReplaceAll(usage[idx+1:], " or ", ","), ",") {
				token = strings.TrimSpace(token)
				token = strings.TrimPrefix(token, "or ")
				if token != "" {
					out = append(out, token)
				}
			}
			return out
		}
	}
	t.Fatal("the import file command was not found")
	return nil
}
