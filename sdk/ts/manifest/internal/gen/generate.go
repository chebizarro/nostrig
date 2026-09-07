// Package gen renders the TypeScript SDK's typed contract from the published v1
// method manifest.
//
// It is a GO package living beside the TypeScript it emits, and that placement is
// deliberate. The generator has to run in the same gate that owns the contract,
// which is the Go gate: if the TypeScript contract could only be checked by a
// job that needs pnpm, then a contract change made by somebody without Node
// would land with the TypeScript client silently stale. Generating from Go means
// `go test ./...` catches TypeScript drift, with no Node installed at all.
//
// Nothing under sdk/ts/manifest/src ever imports this. The emitted file is the
// only thing that crosses the boundary, exactly as it is for the Go SDK.
package gen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"text/template"
)

// Manifest is the published method manifest, decoded.
//
// It is decoded into this package's own types rather than imported from the
// service packages for the same reason the Go SDK's generator does it: the
// published JSON is the whole contract, and depending on the service's types
// would make the generator care about a build the SDK must not care about.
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

// Render produces the generated TypeScript source for the SDK's contract module.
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

	profileNames := make([]string, 0, len(manifest.ScopeProfiles))
	for _, profile := range manifest.ScopeProfiles {
		profileNames = append(profileNames, profile.Profile)
	}

	data := struct {
		Contract     Contract
		Manifest     Manifest
		ProfileNames []string
	}{Contract: contract, Manifest: manifest, ProfileNames: profileNames}

	var buffer bytes.Buffer
	if err := contractTemplate.Execute(&buffer, data); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// tsIdentifier renders a method or profile name as a TypeScript identifier.
func tsIdentifier(prefix, value string) string {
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

// tsList renders a string slice as a readonly TypeScript array literal.
func tsList(values []string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprintf("%q", value))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// tsProfileList renders a profile slice as TypeScript ScopeProfile literals.
func tsProfileList(values []string) string {
	return tsList(values)
}

var contractTemplate = template.Must(template.New("contract").Funcs(template.FuncMap{
	"ident":    tsIdentifier,
	"list":     tsList,
	"profiles": tsProfileList,
}).Parse(`// Code generated from the published Manifest v1 API contract. DO NOT EDIT.
//
// Source: docs/api/v1/method-manifest.json and docs/api/v1/schema-contract.json.
// Regenerate with: make sdk-ts-contract
//
// This file is the TypeScript SDK's whole knowledge of the wire contract. If the
// published contract moves, TestGeneratedTypeScriptContractMatchesThePublishedManifest
// fails -- in the GO gate, with no Node required -- and this file must be
// regenerated. That is what keeps a client from being compiled against a
// contract the coordinator no longer serves.

/** The published v1 schema identity this SDK was generated against. */
export const CONTRACT_SCHEMA_ID = {{ printf "%q" .Contract.SchemaID }}

/** Names the published contract generation. */
export const CONTRACT_VERSION = {{ printf "%q" .Contract.Version }}

/** Names the manifest this file was generated from. */
export const METHOD_MANIFEST_VERSION = {{ printf "%q" .Manifest.Version }}

/**
 * The closed v1 scope-profile vocabulary. Extending it requires a new schema
 * name on the coordinator, so this list is complete by construction rather than
 * by convention.
 */
export const ALL_SCOPE_PROFILES = {{ profiles .ProfileNames }} as const

export type ScopeProfile = (typeof ALL_SCOPE_PROFILES)[number]

/**
 * Canonical registry method names, so a caller names a capability the contract
 * publishes rather than a string it typed.
 */
export const Method = {
{{- range .Manifest.Methods }}
  {{ ident "" .Method }}: {{ printf "%q" .Method }},
{{- end }}
} as const

export type MethodName = (typeof Method)[keyof typeof Method]

/** One method as the published contract states it. */
export interface MethodInfo {
  readonly method: string
  readonly mutation: string
  readonly resource: string
  readonly read: boolean
  readonly allowedRoles: readonly string[]
  readonly requiredParams: readonly string[]
  readonly optionalParams: readonly string[]
  readonly scopeProfiles: readonly ScopeProfile[]
  /**
   * The root Query fields that reach this method. EMPTY for a method the v1
   * GraphQL surface exposes no field for -- an installation may admit such a
   * method and still find nothing to call, and the SDK says so rather than
   * sending a request that cannot work.
   */
  readonly graphqlFields: readonly string[]
}

export const SCOPE_PROFILE_METHODS: Readonly<Record<ScopeProfile, readonly string[]>> = {
{{- range .Manifest.ScopeProfiles }}
  {{ printf "%q" .Profile }}: {{ list .Methods }},
{{- end }}
}

export const METHOD_INFO: Readonly<Record<string, MethodInfo>> = {
{{- range .Manifest.Methods }}
  {{ printf "%q" .Method }}: {
    method: {{ printf "%q" .Method }},
    mutation: {{ printf "%q" .Mutation }},
    resource: {{ printf "%q" .Resource }},
    read: {{ .Read }},
    allowedRoles: {{ list .AllowedRoles }},
    requiredParams: {{ list .RequiredParams }},
    optionalParams: {{ list .OptionalParams }},
    scopeProfiles: {{ profiles .ScopeProfiles }},
    graphqlFields: {{ list .GraphQLFields }},
  },
{{- end }}
}
`))
