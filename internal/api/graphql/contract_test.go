package graphql

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

var updateContract = flag.Bool("update-contract", false, "rewrite the checked-in public API contract fixtures")

const (
	contractFixture = "testdata/schema-contract.v1.json"
	surfaceFixture  = "testdata/schema-surface.v1.json"
	manifestFixture = "testdata/method-manifest.v1.json"
)

func writeFixture(t *testing.T, path string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("rewrote", path)
}

func readFixture(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with -update-contract)", path, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

// The contract fixture is the CURRENT bytes: any change to the schema document
// or to a generated catalog moves the schema ID and fails here.
//
// It is a review gate, not a prohibition. It does not say a change is wrong; it
// says a change happened and somebody has to say so out loud. Whether the change
// was ALLOWED inside v1 is the surface floor's question, asserted below.
func TestSchemaContractBytesAreFrozen(t *testing.T) {
	contract, err := SchemaContract()
	if err != nil {
		t.Fatal(err)
	}
	if *updateContract {
		writeFixture(t, contractFixture, contract)
		return
	}
	var expected SchemaContractV1
	readFixture(t, contractFixture, &expected)
	if expected != contract {
		t.Fatalf("the published v1 API contract moved.\n  want %+v\n  got  %+v\n"+
			"If the change is intended AND additive, regenerate with:\n"+
			"  go test ./internal/api/graphql -run TestSchemaContractBytesAreFrozen -update-contract\n"+
			"If it removes or narrows anything, it is a BREAKING change and belongs under a new schema name.",
			expected, contract)
	}
	if contract.Version != SchemaContractVersion {
		t.Fatalf("contract version = %q", contract.Version)
	}
}

// The surface fixture is the v1 FLOOR, and it is never regenerated inside v1.
//
// A strictly additive change passes it untouched. A removal or a narrowing
// cannot be made to pass at all, which is the whole point: the only way through
// is a new schema name.
func TestCurrentSchemaIsCompatibleWithTheFrozenV1Floor(t *testing.T) {
	current, err := SchemaSurface()
	if err != nil {
		t.Fatal(err)
	}
	if *updateContract {
		// The floor is written once, when v1 is frozen. Re-authoring it later
		// would turn the promise into whatever the code happens to say, which
		// is the failure this fixture exists to prevent -- so regeneration is
		// allowed only while the file does not yet exist.
		if _, err := os.Stat(surfaceFixture); err == nil {
			t.Fatalf("%s already exists: the v1 floor is frozen and may not be re-authored. "+
				"A change that cannot satisfy it is a breaking change and belongs under a new schema name.", surfaceFixture)
		}
		writeFixture(t, surfaceFixture, current)
		return
	}
	var floor SchemaSurfaceV1
	readFixture(t, surfaceFixture, &floor)
	if breakages := CompareSchemaSurface(floor, current); len(breakages) != 0 {
		rendered := make([]string, 0, len(breakages))
		for _, breakage := range breakages {
			rendered = append(rendered, "  - "+breakage.String())
		}
		t.Fatalf("this change breaks the frozen v1 API floor:\n%s\n\n"+
			"Removing a type, field, enum member, argument, or method -- or making an input\n"+
			"required that was not -- is a BREAKING change. It cannot be released inside v1;\n"+
			"it belongs under a new schema name (v2).", strings.Join(rendered, "\n"))
	}
	if floor.Version != SchemaSurfaceVersion {
		t.Fatalf("floor version = %q", floor.Version)
	}
}

func TestMethodManifestMatchesTheCheckedInContract(t *testing.T) {
	manifest := MethodManifest()
	if *updateContract {
		writeFixture(t, manifestFixture, manifest)
		return
	}
	var expected MethodManifestV1
	readFixture(t, manifestFixture, &expected)
	got, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("the method manifest moved; regenerate with -update-contract")
	}
}

// The manifest is a client's machine-checkable view of the wire contract, so it
// must describe exactly the registered method set -- no more, no fewer -- and
// its scope-profile membership must agree with the frozen profile table.
func TestMethodManifestDescribesExactlyTheRegisteredMethods(t *testing.T) {
	manifest := MethodManifest()
	registered := map[string]taskfabric.MethodDescriptor{}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		registered[descriptor.Name] = descriptor
	}
	if len(manifest.Methods) != len(registered) {
		t.Fatalf("manifest describes %d methods, registry has %d", len(manifest.Methods), len(registered))
	}
	seen := map[string]struct{}{}
	for _, entry := range manifest.Methods {
		descriptor, ok := registered[entry.Method]
		if !ok {
			t.Fatalf("manifest names unregistered method %q", entry.Method)
		}
		if _, duplicate := seen[entry.Method]; duplicate {
			t.Fatalf("manifest names %q twice", entry.Method)
		}
		seen[entry.Method] = struct{}{}
		if strings.Join(entry.RequiredParams, ",") != strings.Join(sortedStrings(descriptor.Parameters.Required), ",") {
			t.Errorf("%s required params drifted: %v", entry.Method, entry.RequiredParams)
		}
		if strings.Join(entry.AllowedRoles, ",") != strings.Join(sortedRoles(descriptor.AllowedRoles), ",") {
			t.Errorf("%s allowed roles drifted: %v", entry.Method, entry.AllowedRoles)
		}
	}
	// Scope-profile membership is the same fact the registry ceiling encodes.
	// A client planning against this manifest must reach the same conclusion the
	// coordinator will.
	for _, entry := range manifest.Methods {
		fromTable := []string{}
		for _, profile := range protocol.AppScopeProfiles() {
			methods, _ := protocol.AppScopeProfileMethods(profile)
			for _, method := range methods {
				if method == entry.Method {
					fromTable = append(fromTable, string(profile))
				}
			}
		}
		sort.Strings(fromTable)
		if strings.Join(entry.ScopeProfiles, ",") != strings.Join(fromTable, ",") {
			t.Errorf("%s scope profiles = %v, table says %v", entry.Method, entry.ScopeProfiles, fromTable)
		}
		// A method an installed app can reach is exactly a method in a profile.
		admitsApps := false
		for _, role := range entry.AllowedRoles {
			if role == string(taskfabric.RoleIntegrationBot) {
				admitsApps = true
			}
		}
		if admitsApps != (len(entry.ScopeProfiles) != 0) {
			t.Errorf("%s admits integration-bot=%v but has %d scope profiles", entry.Method, admitsApps, len(entry.ScopeProfiles))
		}
	}
	// The manifest restates the whole closed profile vocabulary, so a client
	// needs one document rather than two.
	if len(manifest.ScopeProfiles) != len(protocol.AppScopeProfiles()) {
		t.Fatalf("manifest publishes %d scope profiles, vocabulary has %d",
			len(manifest.ScopeProfiles), len(protocol.AppScopeProfiles()))
	}
}

// The comparator is the thing the freeze test trusts, so its own behaviour is
// asserted directly: every documented breaking shape must be reported, and
// every documented additive shape must not be.
func TestCompatibilityComparatorClassifiesBreakingAndAdditiveChanges(t *testing.T) {
	floor := SchemaSurfaceV1{
		Version: SchemaSurfaceVersion,
		Types: []SchemaTypeV1{{
			Name: "Thing", Kind: "OBJECT",
			Fields: []SchemaFieldV1{
				{Name: "id", Type: "String!"},
				{Name: "note", Type: "String", Args: []SchemaFieldV1{{Name: "limit", Type: "Int"}}},
			},
		}, {
			Name: "Choice", Kind: "ENUM", EnumValues: []string{"A", "B"},
		}, {
			Name: "ThingInput", Kind: "INPUT_OBJECT",
			InputFields: []SchemaFieldV1{{Name: "id", Type: "String!"}},
		}},
		Methods: []SchemaMethodV1{{Name: "task/get", Required: []string{"task_id"}}},
	}

	t.Run("identical is compatible", func(t *testing.T) {
		if breakages := CompareSchemaSurface(floor, floor); len(breakages) != 0 {
			t.Fatalf("a surface broke itself: %v", breakages)
		}
	})

	t.Run("additive changes are allowed", func(t *testing.T) {
		grown := cloneSurface(floor)
		grown.Types = append(grown.Types, SchemaTypeV1{Name: "Extra", Kind: "OBJECT"})
		grown.Types[0].Fields = append(grown.Types[0].Fields, SchemaFieldV1{Name: "added", Type: "String"})
		grown.Types[0].Fields[1].Args = append(grown.Types[0].Fields[1].Args, SchemaFieldV1{Name: "offset", Type: "Int"})
		grown.Types[1].EnumValues = append(grown.Types[1].EnumValues, "C")
		grown.Types[2].InputFields = append(grown.Types[2].InputFields, SchemaFieldV1{Name: "optional", Type: "String"})
		grown.Methods = append(grown.Methods, SchemaMethodV1{Name: "task/list"})
		if breakages := CompareSchemaSurface(floor, grown); len(breakages) != 0 {
			t.Fatalf("strictly additive growth was reported as breaking: %v", breakages)
		}
	})

	breaking := map[string]func(s *SchemaSurfaceV1){
		"type removed":            func(s *SchemaSurfaceV1) { s.Types = s.Types[1:] },
		"field removed":           func(s *SchemaSurfaceV1) { s.Types[0].Fields = s.Types[0].Fields[1:] },
		"output nullability lost": func(s *SchemaSurfaceV1) { s.Types[0].Fields[0].Type = "String" },
		"field type changed":      func(s *SchemaSurfaceV1) { s.Types[0].Fields[0].Type = "Int!" },
		"enum member removed":     func(s *SchemaSurfaceV1) { s.Types[1].EnumValues = []string{"A"} },
		"input field removed":     func(s *SchemaSurfaceV1) { s.Types[2].InputFields = nil },
		"new required input": func(s *SchemaSurfaceV1) {
			s.Types[2].InputFields = append(s.Types[2].InputFields, SchemaFieldV1{Name: "mandatory", Type: "String!"})
		},
		"argument removed": func(s *SchemaSurfaceV1) { s.Types[0].Fields[1].Args = nil },
		"new required argument": func(s *SchemaSurfaceV1) {
			s.Types[0].Fields[1].Args = append(s.Types[0].Fields[1].Args, SchemaFieldV1{Name: "must", Type: "Int!"})
		},
		"argument type changed": func(s *SchemaSurfaceV1) { s.Types[0].Fields[1].Args[0].Type = "String" },
		"type kind changed":     func(s *SchemaSurfaceV1) { s.Types[0].Kind = "INTERFACE" },
		"method removed":        func(s *SchemaSurfaceV1) { s.Methods = nil },
		"method parameter now required": func(s *SchemaSurfaceV1) {
			s.Methods[0].Required = append(s.Methods[0].Required, "repo_addr")
		},
	}
	for name, mutate := range breaking {
		t.Run(name, func(t *testing.T) {
			broken := cloneSurface(floor)
			mutate(&broken)
			if breakages := CompareSchemaSurface(floor, broken); len(breakages) == 0 {
				t.Fatalf("%q was not reported as breaking", name)
			}
		})
	}
}

func cloneSurface(in SchemaSurfaceV1) SchemaSurfaceV1 {
	out := in
	out.Types = make([]SchemaTypeV1, len(in.Types))
	for i, typed := range in.Types {
		copied := typed
		copied.Fields = make([]SchemaFieldV1, len(typed.Fields))
		for j, field := range typed.Fields {
			copiedField := field
			copiedField.Args = append([]SchemaFieldV1(nil), field.Args...)
			copied.Fields[j] = copiedField
		}
		copied.InputFields = append([]SchemaFieldV1(nil), typed.InputFields...)
		copied.EnumValues = append([]string(nil), typed.EnumValues...)
		out.Types[i] = copied
	}
	out.Methods = make([]SchemaMethodV1, len(in.Methods))
	for i, method := range in.Methods {
		copied := method
		copied.Required = append([]string(nil), method.Required...)
		out.Methods[i] = copied
	}
	return out
}

// The field-to-method map is published, so it must be true of the running
// server rather than of a comment.
//
// Every declared field is executed against a recording authorizer, and the
// method it actually asked about is compared with the map. That is stronger
// than reading the resolver source: it proves behaviour, and it fails if a
// resolver is ever repointed at a different method.
func TestEveryPublishedQueryFieldAuthorizesAgainstItsDeclaredMethod(t *testing.T) {
	documents := map[string]string{
		"task":                    `{ task(repository:"r", task:"t") { found } }`,
		"tasks":                   `{ tasks(repository:"r") { nextCursor } }`,
		"comments":                `{ comments(repository:"r", task:"t") { comments { id } } }`,
		"search":                  `{ search(repository:"r", text:"x") { nextCursor } }`,
		"taskHistory":             `{ taskHistory(repository:"r", task:"t") { nextCursor } }`,
		"taskConflicts":           `{ taskConflicts(repository:"r", task:"t") { conflicts { field } } }`,
		"taskGraph":               `{ taskGraph(repository:"r", task:"t") { nextCursor } }`,
		"project":                 `{ project(repository:"r", project:"p") { found } }`,
		"projects":                `{ projects(repository:"r") { projects { id } } }`,
		"initiatives":             `{ initiatives(repository:"r") { projects { id } } }`,
		"projectHealth":           `{ projectHealth(repository:"r", project:"p") { updates { eventId } } }`,
		"projectRollup":           `{ projectRollup(repository:"r", project:"p") { rollup { coordinate } } }`,
		"roadmap":                 `{ roadmap(repository:"r") { entries { coordinate } } }`,
		"inbox":                   `{ inbox(repository:"r") { entries { subject } } }`,
		"notificationPreferences": `{ notificationPreferences(repository:"r") { found } }`,
		"cycle":                   `{ cycle(repository:"r", cycle:"c") { found } }`,
		"cycles":                  `{ cycles(repository:"r") { cycles { id } } }`,
		"view":                    `{ view(repository:"r", view:"v") { found } }`,
		"views":                   `{ views(repository:"r") { views { id } } }`,
		"viewRun":                 `{ viewRun(repository:"r", view:"v") { resultDigest } }`,
		"intake":                  `{ intake(repository:"r", intake:"i") { found } }`,
		"intakes":                 `{ intakes(repository:"r") { intakes { intakeId } } }`,
	}
	declared := QueryFieldMethods()
	if len(documents) != len(declared) {
		t.Fatalf("this test exercises %d fields and the map declares %d; a field with no probe proves nothing",
			len(documents), len(declared))
	}
	server, err := NewServer(Dependencies{}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for field, document := range documents {
		want, ok := declared[field]
		if !ok {
			t.Fatalf("field %q is served but not declared in QueryFieldMethods", field)
		}
		t.Run(field, func(t *testing.T) {
			var asked []string
			recorder := AuthorizerFunc(func(_ context.Context, request AuthorizationRequest) (Authorization, error) {
				asked = append(asked, request.Method)
				return Authorization{}, apiError(CodeForbidden, "recorded")
			})
			ctx := WithRequestState(context.Background(), recorder, DefaultCostBudget, time.Now())
			_ = server.Exec(ctx, Request{Query: document})
			if len(asked) == 0 {
				t.Fatalf("%s authorized against nothing", field)
			}
			if asked[0] != want {
				t.Fatalf("%s authorized against %q, the published contract says %q", field, asked[0], want)
			}
		})
	}
	// Every declared method must be a real registry method, or the published
	// map would name a capability no grant can scope.
	for field, method := range declared {
		if !taskfabric.CanonicalMethodName(method) {
			t.Errorf("field %q declares %q, which is not a canonical registry method", field, method)
		}
	}
}

// EVERY read a v1 scope profile admits must have a GraphQL field.
//
// This assertion used to be its own inverse. It pinned a KNOWN GAP: the whole
// notification:read profile and four of project:read's six methods had no field
// at all, so an app installed with either profile authorized perfectly and found
// nothing to call (nostrig-rvzz, found by the itjl SDK build). The gap is closed,
// and the test now says so in the only way that stays true -- by forbidding the
// gap rather than by listing it.
//
// Writes are still legitimately absent, and that is asserted rather than assumed:
// they travel through prepareMutation/submitSignedMutation, never through a
// query field, so a write method that grew one would be a second write path.
func TestEveryReadMethodAProfileAdmitsHasAGraphQLField(t *testing.T) {
	unreachable := map[string][]string{}
	for _, profile := range protocol.AppScopeProfiles() {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		for _, method := range methods {
			if len(QueryFieldsForMethod(method)) == 0 {
				unreachable[string(profile)] = append(unreachable[string(profile)], method)
			}
		}
	}
	for _, profile := range []string{"task:write", "project:write", "comment:write"} {
		methods, _ := protocol.AppScopeProfileMethods(protocol.AppScopeProfile(profile))
		if len(unreachable[profile]) != len(methods) {
			t.Errorf("profile %q has a query field for %d of its %d methods; writes go through prepareMutation",
				profile, len(methods)-len(unreachable[profile]), len(methods))
		}
		delete(unreachable, profile)
	}
	if len(unreachable) != 0 {
		rendered := make([]string, 0, len(unreachable))
		for profile, methods := range unreachable {
			sort.Strings(methods)
			rendered = append(rendered, profile+": "+strings.Join(methods, ","))
		}
		sort.Strings(rendered)
		t.Fatalf("an installed app can hold these read scopes and find nothing to call:\n  %s",
			strings.Join(rendered, "\n  "))
	}
}
