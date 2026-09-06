package graphql

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gql "github.com/graph-gophers/graphql-go"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// This file freezes the v1 API as a PUBLIC CONTRACT.
//
// Two artifacts, and they answer different questions on purpose:
//
//   - SchemaContract is the CURRENT bytes. Any change to the schema document or
//     to either generated catalog moves its digest, and a checked-in fixture
//     fails until the change is acknowledged. It is a review gate, exactly like
//     the mutation-catalog golden: it does not say a change is wrong, it says a
//     change happened.
//
//   - SchemaSurface is the v1 FLOOR. It is frozen and never regenerated inside
//     v1: a compatibility check proves the current surface still contains
//     everything the floor promised, with no field removed and no nullability
//     narrowed. Strictly additive growth passes it untouched; a breaking change
//     cannot be made to pass at all, which is the point -- the only way through
//     is a new schema name.
//
// Breaking vs additive is defined once, here, and both the checker and the
// documentation read this definition:
//
//	BREAKING  removing a type, field, enum member, input field, or registry
//	          method; narrowing a nullable result to non-null on an INPUT;
//	          widening a non-null result to nullable on an OUTPUT; adding a
//	          required input field or a required method parameter; changing a
//	          field's type.
//	ADDITIVE  adding a type, an output field, an enum member, an optional input
//	          field, an optional method parameter, or a whole new method.
const (
	// SchemaContractVersion names the frozen contract generation. A breaking
	// change arrives under a NEW name here, never as a new digest under this
	// one.
	SchemaContractVersion = "manifest.api.schema-contract.v1"
	// SchemaSurfaceVersion names the frozen v1 floor.
	SchemaSurfaceVersion = "manifest.api.schema-surface.v1"
	// MethodManifestVersion names the machine-readable method manifest a client
	// checks its scope-profile plan against.
	MethodManifestVersion = "manifest.api.method-manifest.v1"
)

// SchemaContractV1 is the exact published contract of one build.
type SchemaContractV1 struct {
	Version string `json:"version"`
	// SchemaID is the single value an integrator pins. It commits to the schema
	// document AND to both generated catalogs, because a client generated from
	// the SDL alone would still be wrong if the method contract moved beneath
	// it.
	SchemaID              string `json:"schema_id"`
	SchemaDocumentDigest  string `json:"schema_document_digest"`
	MutationCatalogDigest string `json:"mutation_catalog_digest"`
	ReadCatalogDigest     string `json:"read_catalog_digest"`
	MethodManifestDigest  string `json:"method_manifest_digest"`
	MutationMethodCount   int    `json:"mutation_method_count"`
	ReadMethodCount       int    `json:"read_method_count"`
	TypeCount             int    `json:"type_count"`
}

// SchemaContract computes the current contract.
func SchemaContract() (SchemaContractV1, error) {
	surface, err := SchemaSurface()
	if err != nil {
		return SchemaContractV1{}, err
	}
	mutations := MutationCatalog()
	reads := ReadCatalog()
	manifest := MethodManifest()

	contract := SchemaContractV1{
		Version:               SchemaContractVersion,
		SchemaDocumentDigest:  digestString(SchemaSource()),
		MutationCatalogDigest: digestJSON(mutations),
		ReadCatalogDigest:     digestJSON(reads),
		MethodManifestDigest:  digestJSON(manifest),
		MutationMethodCount:   len(mutations.Methods),
		ReadMethodCount:       len(reads.Methods),
		TypeCount:             len(surface.Types),
	}
	// The identity is framed rather than concatenated: two sections whose
	// contents could run together would let a change in one be cancelled by a
	// change in the other.
	h := sha256.New()
	for _, section := range []struct{ name, value string }{
		{"schema_document", contract.SchemaDocumentDigest},
		{"mutation_catalog", contract.MutationCatalogDigest},
		{"read_catalog", contract.ReadCatalogDigest},
		{"method_manifest", contract.MethodManifestDigest},
	} {
		fmt.Fprintf(h, "%s\n%d\n%s\n", section.name, len(section.value), section.value)
	}
	contract.SchemaID = hex.EncodeToString(h.Sum(nil))
	return contract, nil
}

// SchemaFieldV1 is one field or input field as the contract states it.
type SchemaFieldV1 struct {
	Name string `json:"name"`
	// Type is the rendered GraphQL type reference, wrappers included, so
	// `String` and `String!` are different values and a nullability change is a
	// value change rather than a flag somebody has to remember to compare.
	Type string `json:"type"`
	// Args are an output field's arguments, rendered the same way.
	Args []SchemaFieldV1 `json:"args,omitempty"`
}

// SchemaTypeV1 is one named type's public shape.
type SchemaTypeV1 struct {
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	Fields      []SchemaFieldV1 `json:"fields,omitempty"`
	InputFields []SchemaFieldV1 `json:"input_fields,omitempty"`
	EnumValues  []string        `json:"enum_values,omitempty"`
}

// SchemaSurfaceV1 is the structural surface a compatibility check compares.
type SchemaSurfaceV1 struct {
	Version string         `json:"version"`
	Types   []SchemaTypeV1 `json:"types"`
	// Methods is the registry surface, because a GraphQL field that delegates
	// to a removed method is a break the SDL alone cannot show.
	Methods []SchemaMethodV1 `json:"methods"`
}

// SchemaMethodV1 is one registry method as the public floor records it.
type SchemaMethodV1 struct {
	Name     string   `json:"name"`
	Required []string `json:"required,omitempty"`
}

// SchemaSurface derives the structural surface from real introspection of the
// compiled schema.
//
// It is introspected rather than parsed by hand: the server compiles this
// document with the same library that answers `__schema`, so introspection is
// the only description guaranteed to agree with what a client actually sees.
func SchemaSurface() (SchemaSurfaceV1, error) {
	raw, err := SchemaIntrospection()
	if err != nil {
		return SchemaSurfaceV1{}, err
	}
	// ToJSON returns the introspection result payload itself, so the document
	// root is `__schema` with no `data` envelope around it.
	var document struct {
		Schema struct {
			Types []struct {
				Kind   string `json:"kind"`
				Name   string `json:"name"`
				Fields []struct {
					Name string          `json:"name"`
					Args []introspectArg `json:"args"`
					Type introspectType  `json:"type"`
				} `json:"fields"`
				InputFields []introspectArg `json:"inputFields"`
				EnumValues  []struct {
					Name string `json:"name"`
				} `json:"enumValues"`
			} `json:"types"`
		} `json:"__schema"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return SchemaSurfaceV1{}, fmt.Errorf("decode introspection: %w", err)
	}

	surface := SchemaSurfaceV1{Version: SchemaSurfaceVersion}
	for _, entry := range document.Schema.Types {
		// Introspection meta-types are the library's, not this contract's.
		if strings.HasPrefix(entry.Name, "__") {
			continue
		}
		typed := SchemaTypeV1{Name: entry.Name, Kind: entry.Kind}
		for _, field := range entry.Fields {
			rendered := SchemaFieldV1{Name: field.Name, Type: field.Type.render()}
			for _, arg := range field.Args {
				rendered.Args = append(rendered.Args, SchemaFieldV1{Name: arg.Name, Type: arg.Type.render()})
			}
			sort.Slice(rendered.Args, func(i, j int) bool { return rendered.Args[i].Name < rendered.Args[j].Name })
			typed.Fields = append(typed.Fields, rendered)
		}
		for _, field := range entry.InputFields {
			typed.InputFields = append(typed.InputFields, SchemaFieldV1{Name: field.Name, Type: field.Type.render()})
		}
		for _, value := range entry.EnumValues {
			typed.EnumValues = append(typed.EnumValues, value.Name)
		}
		sort.Slice(typed.Fields, func(i, j int) bool { return typed.Fields[i].Name < typed.Fields[j].Name })
		sort.Slice(typed.InputFields, func(i, j int) bool { return typed.InputFields[i].Name < typed.InputFields[j].Name })
		sort.Strings(typed.EnumValues)
		surface.Types = append(surface.Types, typed)
	}
	sort.Slice(surface.Types, func(i, j int) bool { return surface.Types[i].Name < surface.Types[j].Name })

	for _, descriptor := range taskfabric.MethodDescriptors() {
		surface.Methods = append(surface.Methods, SchemaMethodV1{
			Name: descriptor.Name, Required: sortedStrings(descriptor.Parameters.Required),
		})
	}
	sort.Slice(surface.Methods, func(i, j int) bool { return surface.Methods[i].Name < surface.Methods[j].Name })
	return surface, nil
}

type introspectArg struct {
	Name string         `json:"name"`
	Type introspectType `json:"type"`
}

// introspectType renders a possibly wrapped type reference back into GraphQL
// notation, so nullability and list-ness are part of the compared value.
type introspectType struct {
	Kind   string          `json:"kind"`
	Name   *string         `json:"name"`
	OfType *introspectType `json:"ofType"`
}

func (t introspectType) render() string {
	switch t.Kind {
	case "NON_NULL":
		if t.OfType == nil {
			return "!"
		}
		return t.OfType.render() + "!"
	case "LIST":
		if t.OfType == nil {
			return "[]"
		}
		return "[" + t.OfType.render() + "]"
	default:
		if t.Name == nil {
			return "?"
		}
		return *t.Name
	}
}

// SchemaIntrospection returns the standard introspection document for the
// published schema, which is what a client generator consumes.
//
// It compiles its own schema rather than reusing a serving one, because the
// introspection query is deeper than the per-request depth ceiling this API
// enforces on callers. That ceiling exists to bound work a stranger can ask
// for; an export running in the operator's own process is not that, and
// relaxing it here cannot relax it anywhere a request is served.
func SchemaIntrospection() (result []byte, err error) {
	schema, err := gql.ParseSchema(SchemaSource(), &queryResolver{guard: ReadConsistencyGuard{}},
		gql.UseFieldResolvers(), gql.UseStringDescriptions(),
		gql.MaxDepth(introspectionMaxDepth), gql.MaxParallelism(DefaultMaxParallelism))
	if err != nil {
		return nil, fmt.Errorf("compile schema for introspection: %w", err)
	}
	// ToJSON panics rather than returning an error when the introspection query
	// is refused. Turning that into an error keeps a misconfiguration from
	// taking down an export or a test binary.
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = nil, fmt.Errorf("introspect schema: %v", recovered)
		}
	}()
	raw, err := schema.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("introspect schema: %w", err)
	}
	return raw, nil
}

// introspectionMaxDepth bounds the export-only schema. The introspection query
// the GraphQL specification defines nests deeper than any caller-facing
// document this API accepts.
const introspectionMaxDepth = 32

// SchemaBreakage is one incompatibility between the frozen v1 floor and the
// current surface.
type SchemaBreakage struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
}

func (b SchemaBreakage) String() string {
	return fmt.Sprintf("%s %s: %s", b.Kind, b.Subject, b.Detail)
}

// CompareSchemaSurface reports every way the current surface breaks the frozen
// floor. An empty result means the change is strictly additive and therefore
// allowed inside v1.
//
// Only removals and narrowings are reported. Additions are invisible here on
// purpose: the floor is a promise about what v1 will always contain, not a
// prohibition on containing more.
func CompareSchemaSurface(floor, current SchemaSurfaceV1) []SchemaBreakage {
	var breakages []SchemaBreakage
	currentTypes := map[string]SchemaTypeV1{}
	for _, typed := range current.Types {
		currentTypes[typed.Name] = typed
	}
	for _, promised := range floor.Types {
		actual, ok := currentTypes[promised.Name]
		if !ok {
			breakages = append(breakages, SchemaBreakage{Kind: "type-removed", Subject: promised.Name,
				Detail: "the v1 floor publishes this type and the current schema does not"})
			continue
		}
		if actual.Kind != promised.Kind {
			breakages = append(breakages, SchemaBreakage{Kind: "type-kind-changed", Subject: promised.Name,
				Detail: fmt.Sprintf("was %s, now %s", promised.Kind, actual.Kind)})
		}
		breakages = append(breakages, compareFields(promised.Name, "field", promised.Fields, actual.Fields)...)
		// An input field that became required is a break even though it is an
		// addition: every existing client omits it.
		breakages = append(breakages, compareInputFields(promised.Name, promised.InputFields, actual.InputFields)...)
		actualEnum := map[string]struct{}{}
		for _, value := range actual.EnumValues {
			actualEnum[value] = struct{}{}
		}
		for _, value := range promised.EnumValues {
			if _, ok := actualEnum[value]; !ok {
				breakages = append(breakages, SchemaBreakage{Kind: "enum-member-removed",
					Subject: promised.Name + "." + value, Detail: "the v1 floor publishes this enum member"})
			}
		}
	}

	currentMethods := map[string]SchemaMethodV1{}
	for _, method := range current.Methods {
		currentMethods[method.Name] = method
	}
	for _, promised := range floor.Methods {
		actual, ok := currentMethods[promised.Name]
		if !ok {
			breakages = append(breakages, SchemaBreakage{Kind: "method-removed", Subject: promised.Name,
				Detail: "the v1 floor publishes this method and the registry no longer does"})
			continue
		}
		promisedRequired := map[string]struct{}{}
		for _, name := range promised.Required {
			promisedRequired[name] = struct{}{}
		}
		for _, name := range actual.Required {
			if _, ok := promisedRequired[name]; !ok {
				// A newly required parameter refuses every request an existing
				// client already knows how to build.
				breakages = append(breakages, SchemaBreakage{Kind: "method-parameter-now-required",
					Subject: promised.Name + "." + name, Detail: "the v1 floor did not require this parameter"})
			}
		}
	}
	sort.Slice(breakages, func(i, j int) bool {
		if breakages[i].Kind != breakages[j].Kind {
			return breakages[i].Kind < breakages[j].Kind
		}
		return breakages[i].Subject < breakages[j].Subject
	})
	return breakages
}

func compareFields(owner, label string, floor, current []SchemaFieldV1) []SchemaBreakage {
	var breakages []SchemaBreakage
	actual := map[string]SchemaFieldV1{}
	for _, field := range current {
		actual[field.Name] = field
	}
	for _, promised := range floor {
		got, ok := actual[promised.Name]
		if !ok {
			breakages = append(breakages, SchemaBreakage{Kind: label + "-removed",
				Subject: owner + "." + promised.Name, Detail: "the v1 floor publishes this " + label})
			continue
		}
		if got.Type != promised.Type {
			breakages = append(breakages, SchemaBreakage{Kind: label + "-type-changed",
				Subject: owner + "." + promised.Name,
				Detail:  fmt.Sprintf("was %s, now %s", promised.Type, got.Type)})
		}
		// A newly required argument breaks every existing query for the field.
		promisedArgs := map[string]SchemaFieldV1{}
		for _, arg := range promised.Args {
			promisedArgs[arg.Name] = arg
		}
		for _, arg := range got.Args {
			previous, existed := promisedArgs[arg.Name]
			if !existed {
				if strings.HasSuffix(arg.Type, "!") {
					breakages = append(breakages, SchemaBreakage{Kind: "argument-now-required",
						Subject: owner + "." + promised.Name + "(" + arg.Name + ")",
						Detail:  "a new non-null argument refuses every existing query"})
				}
				continue
			}
			if previous.Type != arg.Type {
				breakages = append(breakages, SchemaBreakage{Kind: "argument-type-changed",
					Subject: owner + "." + promised.Name + "(" + arg.Name + ")",
					Detail:  fmt.Sprintf("was %s, now %s", previous.Type, arg.Type)})
			}
		}
		for _, arg := range promised.Args {
			if _, ok := argByName(got.Args, arg.Name); !ok {
				breakages = append(breakages, SchemaBreakage{Kind: "argument-removed",
					Subject: owner + "." + promised.Name + "(" + arg.Name + ")",
					Detail:  "the v1 floor publishes this argument"})
			}
		}
	}
	return breakages
}

func compareInputFields(owner string, floor, current []SchemaFieldV1) []SchemaBreakage {
	breakages := compareFields(owner, "input-field", floor, current)
	promised := map[string]struct{}{}
	for _, field := range floor {
		promised[field.Name] = struct{}{}
	}
	for _, field := range current {
		if _, existed := promised[field.Name]; existed {
			continue
		}
		if strings.HasSuffix(field.Type, "!") {
			breakages = append(breakages, SchemaBreakage{Kind: "input-field-now-required",
				Subject: owner + "." + field.Name,
				Detail:  "a new non-null input field refuses every existing request"})
		}
	}
	return breakages
}

func argByName(args []SchemaFieldV1, name string) (SchemaFieldV1, bool) {
	for _, arg := range args {
		if arg.Name == name {
			return arg, true
		}
	}
	return SchemaFieldV1{}, false
}

// MethodEntryV1 is one registry method as a client-checkable record.
type MethodEntryV1 struct {
	Method         string   `json:"method"`
	Mutation       string   `json:"mutation,omitempty"`
	Resource       string   `json:"resource,omitempty"`
	Read           bool     `json:"read"`
	AllowedRoles   []string `json:"allowed_roles"`
	RequiredParams []string `json:"required_params,omitempty"`
	OptionalParams []string `json:"optional_params,omitempty"`
	// ScopeProfiles names every v1 app scope profile admitting this method. It
	// is empty for a method no profile admits, which is exactly the set an
	// installed app can never reach -- so a client can machine-check its
	// scope-profile plan against the wire contract instead of guessing.
	ScopeProfiles []string `json:"scope_profiles,omitempty"`
	// GraphQLFields names the root Query fields that reach this method on this
	// API, and is empty for a method the GraphQL surface exposes no field for.
	//
	// The distinction matters and was previously invisible: an app installed
	// with a profile whose methods have no field here authorizes perfectly and
	// then finds nothing to call. Publishing it lets a client discover that
	// before it ships rather than after.
	GraphQLFields []string `json:"graphql_fields,omitempty"`
}

// MethodManifestV1 is the complete machine-readable method surface.
type MethodManifestV1 struct {
	Version string `json:"version"`
	// ScopeProfiles is the frozen v1 vocabulary, restated with its method sets
	// so a client needs exactly one document.
	ScopeProfiles []ScopeProfileEntryV1 `json:"scope_profiles"`
	Methods       []MethodEntryV1       `json:"methods"`
}

// ScopeProfileEntryV1 is one closed scope profile and the methods it admits.
type ScopeProfileEntryV1 struct {
	Profile string   `json:"profile"`
	Methods []string `json:"methods"`
}

// MethodManifest derives the machine-readable manifest from the registry and
// the frozen scope-profile table.
func MethodManifest() MethodManifestV1 {
	manifest := MethodManifestV1{Version: MethodManifestVersion}
	membership := map[string][]string{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		manifest.ScopeProfiles = append(manifest.ScopeProfiles, ScopeProfileEntryV1{
			Profile: string(profile), Methods: methods,
		})
		for _, method := range methods {
			membership[method] = append(membership[method], string(profile))
		}
	}
	reads := map[string]struct{}{}
	for _, method := range taskfabric.ProjectedReadMethods() {
		reads[method] = struct{}{}
	}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		_, isRead := reads[descriptor.Name]
		entry := MethodEntryV1{
			Method: descriptor.Name, Resource: string(descriptor.Resource), Read: isRead,
			AllowedRoles:   sortedRoles(descriptor.AllowedRoles),
			RequiredParams: sortedStrings(descriptor.Parameters.Required),
			OptionalParams: sortedStrings(descriptor.Parameters.Optional),
			ScopeProfiles:  append([]string(nil), membership[descriptor.Name]...),
			GraphQLFields:  QueryFieldsForMethod(descriptor.Name),
		}
		if descriptor.Mutation != taskfabric.MutationNone {
			entry.Mutation = string(descriptor.Mutation)
		}
		sort.Strings(entry.ScopeProfiles)
		manifest.Methods = append(manifest.Methods, entry)
	}
	sort.Slice(manifest.Methods, func(i, j int) bool { return manifest.Methods[i].Method < manifest.Methods[j].Method })
	return manifest
}

func digestString(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func digestJSON(value any) string {
	body, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}
