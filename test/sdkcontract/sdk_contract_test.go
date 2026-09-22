// Package sdkcontract holds the cross-boundary checks between the published Go
// SDK and the service that defines the contract it wraps.
//
// The SDK deliberately imports nothing from internal/, so it duplicates two
// things it cannot import: the scope-profile table and the exact refusal
// wording. Duplication that is merely intended drifts; duplication that is
// TESTED does not. These tests live here, outside the SDK, because only this
// side of the boundary may import both.
package sdkcontract

import (
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/api/graphql"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	sdk "github.com/chebizarro/nostrig/sdk/go/manifest"
)

// The SDK's client-side refusal must be byte-identical to the coordinator's,
// over every profile combination and a range of methods.
//
// If they ever diverge, an integrator debugging a refusal would be reading two
// different explanations of one rule -- and would have no way to tell which one
// the authority actually applied.
func TestScopeMessageIsByteIdenticalToTheCoordinator(t *testing.T) {
	profiles := protocol.AppScopeProfiles()
	// Every non-empty subset of the vocabulary, so the rendering of a SET is
	// checked rather than only the single-profile case.
	for mask := 1; mask < 1<<len(profiles); mask++ {
		var chosen []protocol.AppScopeProfile
		var mirrored []sdk.ScopeProfile
		for index, profile := range profiles {
			if mask&(1<<index) == 0 {
				continue
			}
			chosen = append(chosen, profile)
			mirrored = append(mirrored, sdk.ScopeProfile(profile))
		}
		admitted, err := protocol.AppScopeProfileSetMethods(chosen)
		if err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{"task/create", "project/list", "task/delete", "grant/issue"} {
			want := taskfabric.AppInstallationScopeExceededMessage(chosen, method, admitted)
			got := sdk.ScopeExceededMessage(mirrored, method, admitted)
			if got != want {
				t.Fatalf("profiles %v method %s:\n  sdk         %q\n  coordinator %q", chosen, method, got, want)
			}
		}
	}
}

// The SDK's profile table must be the coordinator's, exactly.
func TestSDKScopeProfileTableMatchesTheProtocolVocabulary(t *testing.T) {
	coordinator := protocol.AppScopeProfiles()
	client := sdk.AllScopeProfiles()
	if len(coordinator) != len(client) {
		t.Fatalf("the SDK publishes %d profiles, the vocabulary has %d", len(client), len(coordinator))
	}
	for index, profile := range coordinator {
		if string(client[index]) != string(profile) {
			t.Fatalf("profile %d: sdk %q, coordinator %q", index, client[index], profile)
		}
		want, _ := protocol.AppScopeProfileMethods(profile)
		got, ok := client[index].Methods()
		if !ok {
			t.Fatalf("the SDK has no method set for %q", profile)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("profile %q methods:\n  sdk         %v\n  coordinator %v", profile, got, want)
		}
	}
	// The rendering of a profile set is shared wording too.
	if sdk.ScopeProfileList(client) != protocol.AppScopeProfileList(coordinator) {
		t.Fatalf("profile set rendering differs: %q vs %q",
			sdk.ScopeProfileList(client), protocol.AppScopeProfileList(coordinator))
	}
}

// The SDK's error codes must be the ones the service actually emits.
func TestSDKErrorCodesMatchTheService(t *testing.T) {
	for name, pair := range map[string][2]string{
		"bad user input":      {sdk.CodeBadUserInput, graphql.CodeBadUserInput},
		"not found":           {sdk.CodeNotFound, graphql.CodeNotFound},
		"unauthenticated":     {sdk.CodeUnauthenticated, graphql.CodeUnauthenticated},
		"forbidden":           {sdk.CodeForbidden, graphql.CodeForbidden},
		"incomplete authz":    {sdk.CodeIncompleteAuthorization, graphql.CodeIncompleteAuthorization},
		"incomplete evidence": {sdk.CodeIncompleteEvidence, graphql.CodeIncompleteEvidence},
		"stale snapshot":      {sdk.CodeStaleIndexSnapshot, graphql.CodeStaleIndexSnapshot},
		"integrity":           {sdk.CodeIntegrityViolation, graphql.CodeIntegrityViolation},
		"cost exceeded":       {sdk.CodeQueryCostExceeded, graphql.CodeQueryCostExceeded},
		"rate limited":        {sdk.CodeRateLimited, graphql.CodeRateLimited},
		"unavailable":         {sdk.CodeUnavailable, graphql.CodeUnavailable},
		"conflict":            {sdk.CodeConflict, graphql.CodeConflict},
		"canceled":            {sdk.CodeCanceled, graphql.CodeCanceled},
		"internal":            {sdk.CodeInternal, graphql.CodeInternal},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: sdk %q, service %q", name, pair[0], pair[1])
		}
	}
}

// The service carries the retry hint as the retry_after_seconds extension, the
// same structured channel the code travels in, so a client reads the backoff
// without parsing the human wording. If the extension ever stops matching the
// stated seconds, this fails.
func TestServiceCarriesTheRetryHintInExtensions(t *testing.T) {
	for _, seconds := range []int{1, 7, 45} {
		ext := (&graphql.Error{Code: graphql.CodeRateLimited, RetryAfter: secondsDuration(seconds)}).Extensions()
		got, ok := ext["retry_after_seconds"].(int)
		if !ok || got != seconds {
			t.Fatalf("service emitted retry_after_seconds=%v, want %d", ext["retry_after_seconds"], seconds)
		}
	}
}

// The SDK's NIP-98 constants must be the ones the verifier enforces.
func TestSDKAuthConstantsMatchTheVerifier(t *testing.T) {
	if sdk.KindHTTPAuth != graphql.KindHTTPAuth {
		t.Fatalf("kind: sdk %d, service %d", sdk.KindHTTPAuth, graphql.KindHTTPAuth)
	}
	if sdk.AuthorizationScheme != graphql.AuthorizationScheme {
		t.Fatalf("scheme: sdk %q, service %q", sdk.AuthorizationScheme, graphql.AuthorizationScheme)
	}
	if sdk.GrantTagName != graphql.GrantTagName {
		t.Fatalf("grant tag: sdk %q, service %q", sdk.GrantTagName, graphql.GrantTagName)
	}
	if sdk.MaxAuthEventAge != graphql.MaxAuthEventAge {
		t.Fatalf("max age: sdk %s, service %s", sdk.MaxAuthEventAge, graphql.MaxAuthEventAge)
	}
}

// The SDK's generated contract must be the contract this build publishes.
func TestSDKWasGeneratedAgainstThisBuildsContract(t *testing.T) {
	contract, err := graphql.SchemaContract()
	if err != nil {
		t.Fatal(err)
	}
	if sdk.ContractSchemaID != contract.SchemaID {
		t.Fatalf("the SDK was generated against schema %s; this build publishes %s.\n"+
			"Refresh with `make api-schema` then `make sdk-contract`.", sdk.ContractSchemaID, contract.SchemaID)
	}
}

func secondsDuration(seconds int) time.Duration { return time.Duration(seconds) * time.Second }

// Every GraphQL document the SDK can send must be valid against the published
// schema.
//
// This test exists because its absence was a real defect. The first cut of the
// SDK asked for `evidence { complete }`, a field the schema does not have, and
// every hermetic SDK test passed anyway -- a fake server that echoes canned JSON
// never parses the query it was sent. The end-to-end acceptance walk caught it
// on the first real round trip.
//
// Validating here closes it at the build gate: a document naming a field the
// schema does not publish now fails before anything ships.
func TestEverySDKDocumentIsValidAgainstThePublishedSchema(t *testing.T) {
	server, err := graphql.NewServer(graphql.Dependencies{}, graphql.Config{})
	if err != nil {
		t.Fatal(err)
	}
	documents := sdk.AllDocuments()
	if len(documents) == 0 {
		t.Fatal("the SDK publishes no documents; this test would prove nothing")
	}
	// Representative variables, because the validator checks variable VALUES as
	// well as document shape. They are the shapes the SDK actually sends.
	variables := documentVariables()
	for name, document := range documents {
		values, described := variables[name]
		if !described {
			t.Fatalf("the SDK publishes document %q that this test does not exercise", name)
		}
		t.Run(name, func(t *testing.T) {
			if errs := server.Schema().ValidateWithVariables(document, values); len(errs) != 0 {
				t.Fatalf("the SDK's %s document is not valid against the published schema: %v", name, errs)
			}
		})
	}
	// Every read helper's document must be the one its method names, so the
	// fast-fail check and the document a request carries cannot disagree.
	for method, document := range sdk.Documents() {
		if _, known := sdk.Method(method); !known {
			t.Errorf("the document table names %q, which the contract does not describe", method)
		}
		if strings.TrimSpace(document) == "" {
			t.Errorf("method %q has an empty document", method)
		}
	}
}

// documentVariables is the representative variable set every SDK document is
// validated with.
//
// It is shared rather than duplicated because two copies of it would let one
// test validate a document the other does not, and the certified corpus rests
// on the claim that EVERY document it carries was validated against the schema.
func documentVariables() map[string]map[string]any {
	return map[string]map[string]any{
		"tasks":         {"repository": "r", "limit": 5, "cursor": "", "allowIncomplete": false},
		"task":          {"repository": "r", "task": "t", "allowIncomplete": false},
		"search":        {"repository": "r", "text": "x", "limit": 5, "cursor": "", "allowIncomplete": false},
		"comments":      {"repository": "r", "task": "t", "limit": 5, "allowIncomplete": false},
		"projects":      {"repository": "r", "limit": 5, "allowIncomplete": false},
		"initiatives":   {"repository": "r", "team": "", "limit": 5, "allowIncomplete": false},
		"projectHealth": {"repository": "r", "project": "p", "limit": 5, "allowIncomplete": false},
		"projectRollup": {"repository": "r", "project": "p", "allowIncomplete": false},
		"roadmap": {"repository": "r", "team": "", "includeRollup": false,
			"limit": 5, "allowIncomplete": false},
		"inbox": {"repository": "r", "afterCursor": "", "includeRead": false,
			"limit": 5, "allowIncomplete": false},
		"notificationPreferences": {"repository": "r", "allowIncomplete": false},
		"prepareMutation": {"repository": "r", "method": "task/create",
			"params": map[string]any{"title": "t"}},
		"submitSignedMutation": {"repository": "r", "preparationToken": "tok",
			"signedEvent": map[string]any{"kind": 1900}},
	}
}
