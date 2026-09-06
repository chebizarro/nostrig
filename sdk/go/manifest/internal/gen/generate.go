// Package gen renders the SDK's typed contract from the published v1 method
// manifest.
//
// The SDK is generated rather than hand-written for the same reason the public
// catalogs are generated from the registry: a hand-maintained copy of a contract
// drifts from the contract, and the drift is invisible until a client sends a
// request the coordinator refuses. Here the drift is caught by a test that
// regenerates and diffs, so a moved contract fails the build of anything that
// depends on it.
package gen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"sort"
	"strings"
	"text/template"
)

// Manifest is the published method manifest, decoded.
//
// It is decoded into the SDK's own types rather than imported from the service
// packages, because this SDK must remain publishable on its own: it may not
// depend on anything under internal/, and the published JSON is the whole
// contract it needs.
type Manifest struct {
	Version       string          `json:"version"`
	ScopeProfiles []ProfileEntry  `json:"scope_profiles"`
	Methods       []ManifestEntry `json:"methods"`
}

type ProfileEntry struct {
	Profile string   `json:"profile"`
	Methods []string `json:"methods"`
}

type ManifestEntry struct {
	Method         string   `json:"method"`
	Mutation       string   `json:"mutation,omitempty"`
	Resource       string   `json:"resource,omitempty"`
	Read           bool     `json:"read"`
	AllowedRoles   []string `json:"allowed_roles"`
	RequiredParams []string `json:"required_params,omitempty"`
	OptionalParams []string `json:"optional_params,omitempty"`
	ScopeProfiles  []string `json:"scope_profiles,omitempty"`
	GraphQLFields  []string `json:"graphql_fields,omitempty"`
}

// Contract is the published contract digest record.
type Contract struct {
	Version  string `json:"version"`
	SchemaID string `json:"schema_id"`
}

// Render produces the generated Go source for the SDK's contract package.
func Render(manifestJSON, contractJSON []byte) ([]byte, error) {
	var manifest Manifest
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return nil, fmt.Errorf("decode method manifest: %w", err)
	}
	var contract Contract
	if err := json.Unmarshal(contractJSON, &contract); err != nil {
		return nil, fmt.Errorf("decode schema contract: %w", err)
	}
	if len(manifest.Methods) == 0 || len(manifest.ScopeProfiles) == 0 {
		return nil, fmt.Errorf("the published manifest describes no methods or no scope profiles")
	}

	sort.Slice(manifest.Methods, func(i, j int) bool { return manifest.Methods[i].Method < manifest.Methods[j].Method })
	sort.Slice(manifest.ScopeProfiles, func(i, j int) bool {
		return manifest.ScopeProfiles[i].Profile < manifest.ScopeProfiles[j].Profile
	})

	data := struct {
		Contract Contract
		Manifest Manifest
	}{Contract: contract, Manifest: manifest}

	var buffer bytes.Buffer
	if err := contractTemplate.Execute(&buffer, data); err != nil {
		return nil, err
	}
	formatted, err := format.Source(buffer.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format generated contract: %w\n%s", err, buffer.String())
	}
	return formatted, nil
}

// goIdentifier renders a method or profile name as an exported Go identifier.
func goIdentifier(prefix, value string) string {
	var out strings.Builder
	out.WriteString(prefix)
	upper := true
	for _, r := range value {
		switch r {
		case '/', '-', ':', '_', '.':
			upper = true
			continue
		}
		if upper {
			out.WriteString(strings.ToUpper(string(r)))
			upper = false
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func quoteList(values []string) string {
	if len(values) == 0 {
		return "nil"
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprintf("%q", value))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

var contractTemplate = template.Must(template.New("contract").Funcs(template.FuncMap{
	"ident": goIdentifier,
	"list":  quoteList,
}).Parse(`// Code generated from the published Manifest v1 API contract. DO NOT EDIT.
//
// Source: docs/api/v1/method-manifest.json and docs/api/v1/schema-contract.json.
// Regenerate with: go generate ./sdk/go/manifest/...
//
// This file is the SDK's whole knowledge of the wire contract. If the published
// contract moves, TestGeneratedContractMatchesThePublishedManifest fails and
// this file must be regenerated -- which is what keeps a client from being
// compiled against a contract the coordinator no longer serves.

package manifest

// ContractSchemaID is the published v1 schema identity this SDK was generated
// against. A client may report it so a mismatch with a deployment is a fact
// somebody can see rather than a puzzle.
const ContractSchemaID = {{ printf "%q" .Contract.SchemaID }}

// ContractVersion names the published contract generation.
const ContractVersion = {{ printf "%q" .Contract.Version }}

// MethodManifestVersion names the manifest this file was generated from.
const MethodManifestVersion = {{ printf "%q" .Manifest.Version }}

// ScopeProfile is the closed v1 scope-profile vocabulary. Extending it requires
// a new schema name on the coordinator, so this list is complete by
// construction rather than by convention.
type ScopeProfile string

const (
{{- range .Manifest.ScopeProfiles }}
	{{ ident "Scope" .Profile }} ScopeProfile = {{ printf "%q" .Profile }}
{{- end }}
)

// AllScopeProfiles returns the complete sorted vocabulary.
func AllScopeProfiles() []ScopeProfile {
	return []ScopeProfile{
{{- range .Manifest.ScopeProfiles }}
		{{ ident "Scope" .Profile }},
{{- end }}
	}
}

// Canonical registry method names. They are constants so a caller names a
// capability the contract publishes rather than a string it typed.
const (
{{- range .Manifest.Methods }}
	{{ ident "Method" .Method }} = {{ printf "%q" .Method }}
{{- end }}
)

// MethodInfo is one method as the published contract states it.
type MethodInfo struct {
	Method         string
	Mutation       string
	Resource       string
	Read           bool
	AllowedRoles   []string
	RequiredParams []string
	OptionalParams []string
	ScopeProfiles  []ScopeProfile
	// GraphQLFields names the root Query fields that reach this method. It is
	// EMPTY for a method the v1 GraphQL surface exposes no field for -- an
	// installation may admit such a method and still find nothing to call here,
	// and the SDK says so rather than sending a request that cannot work.
	GraphQLFields []string
}

var scopeProfileMethods = map[ScopeProfile][]string{
{{- range .Manifest.ScopeProfiles }}
	{{ ident "Scope" .Profile }}: {{ list .Methods }},
{{- end }}
}

var methodInfo = map[string]MethodInfo{
{{- range .Manifest.Methods }}
	{{ printf "%q" .Method }}: {
		Method: {{ printf "%q" .Method }},
		{{- if .Mutation }}
		Mutation: {{ printf "%q" .Mutation }},
		{{- end }}
		Resource: {{ printf "%q" .Resource }},
		Read: {{ .Read }},
		AllowedRoles: []string{{ list .AllowedRoles }},
		{{- if .RequiredParams }}
		RequiredParams: []string{{ list .RequiredParams }},
		{{- end }}
		{{- if .OptionalParams }}
		OptionalParams: []string{{ list .OptionalParams }},
		{{- end }}
		{{- if .ScopeProfiles }}
		ScopeProfiles: []ScopeProfile{
			{{- range .ScopeProfiles }}
			{{ ident "Scope" . }},
			{{- end }}
		},
		{{- end }}
		{{- if .GraphQLFields }}
		GraphQLFields: []string{{ list .GraphQLFields }},
		{{- end }}
	},
{{- end }}
}
`))
