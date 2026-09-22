package sdkcontract

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/api/graphql"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	sdk "github.com/chebizarro/nostrig/sdk/go/manifest"
)

// The certified SDK contract corpus (nostrig-firt).
//
// # Why a corpus, and why here
//
// The Go SDK's certification is a set of tests in this package that compare the
// SDK's duplicated constants against the coordinator's, directly, in one
// process. That works because both ends are Go. A TypeScript SDK cannot be
// checked that way: it does not run in a Go test, and Go does not run in vitest.
//
// The repository already solved this problem thirteen times over, for the
// browser peer: the Go package that owns the semantics emits a frozen corpus,
// and the TypeScript port reads THAT PATH -- never a copy -- and must reproduce
// it. That arrangement is what `docs/acceptance/phase3-cross-language-convergence.md`
// audits, and it is the template the item asked for.
//
// So this file adds the Go end. It emits every fact both SDKs must agree on, and
// the emission is itself checked against the coordinator by the tests already in
// this package -- so the corpus cannot certify the two clients against a third,
// wrong answer.
//
// # Why this package and not a new test/tssdkcontract
//
// The item asked for an honest decision between extending this package and
// standing up a parallel one. Extending won, for one reason that outweighs the
// tidiness of a separate directory: the refusal-wording matrix must exist
// EXACTLY ONCE.
//
// This is the only package in the tree permitted to import both `internal/...`
// and the published SDK -- that is its stated reason to exist. A parallel
// `test/tssdkcontract` would need precisely the same imports and would rebuild
// precisely the same matrix, and the two copies would then be free to drift
// apart while both reported agreement. That is the exact failure the corpus
// discipline exists to prevent, so recreating it in the certification itself
// would have been self-defeating.
//
// The cost of the decision is stated rather than hidden: this package now has
// two jobs -- certifying the Go SDK in-process, and emitting the corpus the
// TypeScript SDK certifies against. They are separated by file, and the corpus
// is generated from the coordinator rather than from the Go SDK, so a Go SDK
// defect cannot propagate into the TypeScript client through it.

var updateCorpus = flag.Bool("update-corpus", false, "rewrite the certified SDK contract corpus")

const (
	corpusPath   = "testdata/v1/sdk-contract.json"
	corpusSchema = "manifest.sdk-contract-corpus.v1"
)

// sdkContractCorpus is every fact a second-language SDK must reproduce.
//
// Each section exists because a client that got it wrong would fail in a way an
// integrator could not diagnose:
//
//   - the scope table and the refusal wording, because a client that explained
//     the rule in its own words would explain it differently from the authority
//     enforcing it;
//   - the error codes, because a client branches on them;
//   - the NIP-98 constants, because a header built to different constants is
//     rejected as unauthenticated with no hint why;
//   - the rate-limit wording, because the retry hint is parsed out of it;
//   - the served-method table, because it is what tells a client a call cannot
//     work before it spends a signature.
type sdkContractCorpus struct {
	Schema string `json:"schema"`
	// Note is in the artifact rather than only in this file, because whoever
	// opens the JSON first is the person who needs it.
	Note                  string                  `json:"note"`
	ContractVersion       string                  `json:"contract_version"`
	ContractSchemaID      string                  `json:"contract_schema_id"`
	MethodManifestVersion string                  `json:"method_manifest_version"`
	ScopeProfiles         []corpusProfile         `json:"scope_profiles"`
	ProfileSets           []corpusProfileSet      `json:"profile_sets"`
	ErrorCodes            map[string]string       `json:"error_codes"`
	NIP98                 corpusNIP98             `json:"nip98"`
	RateLimitMessages     []corpusRateLimit       `json:"rate_limit_messages"`
	Methods               []corpusMethodServing   `json:"methods"`
	ProfileReachability   []corpusProfileReadable `json:"profile_reachability"`
	// Documents is the one section sourced from the reference Go SDK rather
	// than from the coordinator, and it is called out here rather than left to
	// be noticed.
	//
	// It is admissible for a specific reason: every document below is parsed
	// against the coordinator's real published schema by
	// TestEverySDKDocumentIsValidAgainstThePublishedSchema, in this same
	// package. So the corpus carries documents that are PROVEN valid against
	// the SDL, and a second-language SDK that reproduces them byte-for-byte
	// inherits that proof without shipping a GraphQL parser to re-derive it.
	//
	// A document that asked for a field the schema does not publish would fail
	// the schema test before it ever reached this corpus.
	Documents map[string]string `json:"documents"`
}

type corpusProfile struct {
	Profile string   `json:"profile"`
	Methods []string `json:"methods"`
}

// corpusProfileSet is one non-empty subset of the scope vocabulary, with
// everything a client must derive from it.
//
// The admitted union is carried ONCE per set rather than repeated on every
// refusal, and that is a certification decision rather than a size one: a client
// handed the union on every row would never have to compute it, so a client
// whose union logic was wrong could still reproduce every message. Here it has
// to build the union to check `admitted`, and then use its own union to build
// the message.
type corpusProfileSet struct {
	Profiles []string             `json:"profiles"`
	Rendered string               `json:"rendered"`
	Admitted []string             `json:"admitted"`
	Refusals []corpusScopeRefusal `json:"refusals"`
}

type corpusScopeRefusal struct {
	Method  string `json:"method"`
	Message string `json:"message"`
}

type corpusNIP98 struct {
	Kind                int    `json:"kind"`
	AuthorizationScheme string `json:"authorization_scheme"`
	GrantTagName        string `json:"grant_tag_name"`
	MaxEventAgeSeconds  int    `json:"max_event_age_seconds"`
}

type corpusRateLimit struct {
	Seconds int    `json:"seconds"`
	Message string `json:"message"`
}

type corpusMethodServing struct {
	Method          string   `json:"method"`
	Mutation        string   `json:"mutation"`
	GraphQLFields   []string `json:"graphql_fields"`
	ScopeProfiles   []string `json:"scope_profiles"`
	ServedByThisAPI bool     `json:"served_by_this_api"`
}

type corpusProfileReadable struct {
	Profile string `json:"profile"`
	// EveryMethodServed restates, per profile, the property nostrig-rvzz
	// established: an installed app can reach everything its profile admits.
	EveryMethodServed bool `json:"every_method_served"`
}

// hex64 builds a 64-character hex string, for an installation the fast-fail
// validator will accept. Nothing is signed with it.
func hex64(r byte) string { return strings.Repeat(string(r), 64) }

// refusalMatrixMethods is the method set the wording matrix is taken over.
//
// It deliberately mixes a method some profiles admit (task/create,
// project/list), one no profile admits (grant/issue), and one excluded from the
// profile that looks like it should hold it (task/delete is not in task:write).
// A matrix over admitted methods alone would never exercise the wording that
// actually matters.
var refusalMatrixMethods = []string{"task/create", "project/list", "task/delete", "grant/issue", "inbox/list"}

// rateLimitSeconds spans the boundary the parser cares about (1) as well as
// ordinary and two-digit values.
var rateLimitSeconds = []int{1, 7, 45, 120}

// buildCorpus derives the corpus from the COORDINATOR, never from either SDK.
//
// That direction is the whole point. A corpus derived from the Go SDK would
// certify the TypeScript SDK against the Go SDK's opinion, so a Go SDK defect
// would propagate silently into the second client and both would agree on the
// wrong answer.
func buildCorpus(t *testing.T) sdkContractCorpus {
	t.Helper()
	contract, err := graphql.SchemaContract()
	if err != nil {
		t.Fatal(err)
	}
	manifest := graphql.MethodManifest()

	corpus := sdkContractCorpus{
		Schema: corpusSchema,
		Note: "Generated from the coordinator by test/sdkcontract. Read in place by " +
			"sdk/ts/manifest; never copied. Regenerate with `make sdk-contract-corpus`.",
		ContractVersion:       contract.Version,
		ContractSchemaID:      contract.SchemaID,
		MethodManifestVersion: manifest.Version,
		ErrorCodes: map[string]string{
			"BAD_USER_INPUT":           graphql.CodeBadUserInput,
			"NOT_FOUND":                graphql.CodeNotFound,
			"UNAUTHENTICATED":          graphql.CodeUnauthenticated,
			"FORBIDDEN":                graphql.CodeForbidden,
			"INCOMPLETE_AUTHORIZATION": graphql.CodeIncompleteAuthorization,
			"INCOMPLETE_EVIDENCE":      graphql.CodeIncompleteEvidence,
			"STALE_INDEX_SNAPSHOT":     graphql.CodeStaleIndexSnapshot,
			"INTEGRITY_VIOLATION":      graphql.CodeIntegrityViolation,
			"QUERY_COST_EXCEEDED":      graphql.CodeQueryCostExceeded,
			"RATE_LIMITED":             graphql.CodeRateLimited,
			"UNAVAILABLE":              graphql.CodeUnavailable,
			"CONFLICT":                 graphql.CodeConflict,
			"CANCELED":                 graphql.CodeCanceled,
			"INTERNAL":                 graphql.CodeInternal,
		},
		NIP98: corpusNIP98{
			Kind:                graphql.KindHTTPAuth,
			AuthorizationScheme: graphql.AuthorizationScheme,
			GrantTagName:        graphql.GrantTagName,
			MaxEventAgeSeconds:  int(graphql.MaxAuthEventAge / time.Second),
		},
	}

	profiles := protocol.AppScopeProfiles()
	for _, profile := range profiles {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		corpus.ScopeProfiles = append(corpus.ScopeProfiles, corpusProfile{
			Profile: string(profile), Methods: methods,
		})
	}

	// Every non-empty subset, so the rendering of a SET is certified rather than
	// only the single-profile case. A client that joined profiles with ", "
	// instead of "," would pass a one-profile test and fail every real one.
	for mask := 1; mask < 1<<len(profiles); mask++ {
		var chosen []protocol.AppScopeProfile
		var names []string
		for index, profile := range profiles {
			if mask&(1<<index) == 0 {
				continue
			}
			chosen = append(chosen, profile)
			names = append(names, string(profile))
		}
		admitted, err := protocol.AppScopeProfileSetMethods(chosen)
		if err != nil {
			t.Fatal(err)
		}
		set := corpusProfileSet{
			Profiles: names, Rendered: protocol.AppScopeProfileList(chosen), Admitted: admitted,
		}
		for _, method := range refusalMatrixMethods {
			set.Refusals = append(set.Refusals, corpusScopeRefusal{
				Method:  method,
				Message: taskfabric.AppInstallationScopeExceededMessage(chosen, method, admitted),
			})
		}
		corpus.ProfileSets = append(corpus.ProfileSets, set)
	}

	for _, seconds := range rateLimitSeconds {
		corpus.RateLimitMessages = append(corpus.RateLimitMessages, corpusRateLimit{
			Seconds: seconds,
			Message: graphql.RateLimitedMessage(time.Duration(seconds) * time.Second),
		})
	}

	for _, entry := range manifest.Methods {
		fields := entry.GraphQLFields
		if fields == nil {
			fields = []string{}
		}
		scopes := entry.ScopeProfiles
		if scopes == nil {
			scopes = []string{}
		}
		corpus.Methods = append(corpus.Methods, corpusMethodServing{
			Method: entry.Method, Mutation: entry.Mutation,
			GraphQLFields: fields, ScopeProfiles: scopes,
			// The rule, stated once, in the artifact: a mutation is reachable
			// through prepareMutation whatever its name; everything else needs a
			// root Query field.
			ServedByThisAPI: entry.Mutation != "" || len(entry.GraphQLFields) != 0,
		})
	}

	corpus.Documents = sdk.AllDocuments()

	served := map[string]bool{}
	for _, entry := range corpus.Methods {
		served[entry.Method] = entry.ServedByThisAPI
	}
	for _, profile := range profiles {
		methods, _ := protocol.AppScopeProfileMethods(profile)
		every := true
		for _, method := range methods {
			if !served[method] {
				every = false
			}
		}
		corpus.ProfileReachability = append(corpus.ProfileReachability, corpusProfileReadable{
			Profile: string(profile), EveryMethodServed: every,
		})
	}
	return corpus
}

// TestSDKContractCorpusIsCurrent is the Go end of the certification.
//
// It is the generator AND the gate: the corpus is derived from the coordinator
// on every run and compared with the checked-in bytes, so a coordinator change
// that moves any certified fact fails here rather than in a TypeScript job
// somebody might not run.
func TestSDKContractCorpusIsCurrent(t *testing.T) {
	corpus := buildCorpus(t)
	body, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')

	if *updateCorpus {
		if err := os.MkdirAll(filepath.Dir(corpusPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(corpusPath, body, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Log("rewrote", corpusPath)
		return
	}

	committed, err := os.ReadFile(corpusPath)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with `make sdk-contract-corpus`)", corpusPath, err)
	}
	if !bytes.Equal(bytes.TrimRight(committed, "\n"), bytes.TrimRight(body, "\n")) {
		t.Fatalf("the certified SDK contract corpus is stale.\n" +
			"A fact both SDKs are certified against has moved. If the change is intended,\n" +
			"regenerate with:\n  make sdk-contract-corpus\n" +
			"and re-run the TypeScript certification (`make sdk-ts-test`) before landing it:\n" +
			"regenerating without updating the TypeScript port is exactly the drift this corpus prevents.")
	}
}

// The corpus must agree with the GO SDK too.
//
// Without this the corpus would certify only the TypeScript client, and the two
// SDKs could disagree while each agreed with something. Asserting both ends
// against one artifact is what makes "the two SDKs share a contract" a checked
// statement rather than a claim in a ledger.
func TestTheGoSDKAgreesWithTheCertifiedCorpus(t *testing.T) {
	corpus := buildCorpus(t)

	if sdk.ContractSchemaID != corpus.ContractSchemaID {
		t.Errorf("Go SDK schema id %s, corpus %s", sdk.ContractSchemaID, corpus.ContractSchemaID)
	}
	if sdk.ContractVersion != corpus.ContractVersion {
		t.Errorf("Go SDK contract version %s, corpus %s", sdk.ContractVersion, corpus.ContractVersion)
	}

	profiles := map[string][]string{}
	for _, entry := range corpus.ScopeProfiles {
		profiles[entry.Profile] = entry.Methods
	}
	for _, profile := range sdk.AllScopeProfiles() {
		want, ok := profiles[string(profile)]
		if !ok {
			t.Errorf("the Go SDK publishes profile %q, the corpus does not", profile)
			continue
		}
		got, _ := profile.Methods()
		if len(got) != len(want) {
			t.Errorf("profile %q: Go SDK %v, corpus %v", profile, got, want)
			continue
		}
		for index := range want {
			if got[index] != want[index] {
				t.Errorf("profile %q method %d: Go SDK %q, corpus %q", profile, index, got[index], want[index])
			}
		}
	}

	for _, set := range corpus.ProfileSets {
		mirrored := make([]sdk.ScopeProfile, 0, len(set.Profiles))
		for _, name := range set.Profiles {
			mirrored = append(mirrored, sdk.ScopeProfile(name))
		}
		// The Go SDK computes its own admitted union, exactly as the TypeScript
		// SDK must, and the corpus is what both are held to.
		installation := sdk.Installation{Repository: "30617:" + hex64('a') + ":manifest", Profiles: mirrored}
		admitted, err := installation.AdmittedMethods()
		if err != nil {
			t.Fatalf("profiles %v: %v", set.Profiles, err)
		}
		if strings.Join(admitted, ",") != strings.Join(set.Admitted, ",") {
			t.Fatalf("profiles %v admitted union:\n  go sdk %v\n  corpus %v", set.Profiles, admitted, set.Admitted)
		}
		if got := sdk.ScopeProfileList(mirrored); got != set.Rendered {
			t.Fatalf("profiles %v rendering: go sdk %q, corpus %q", set.Profiles, got, set.Rendered)
		}
		for _, refusal := range set.Refusals {
			if got := sdk.ScopeExceededMessage(mirrored, refusal.Method, admitted); got != refusal.Message {
				t.Fatalf("profiles %v method %s:\n  go sdk %q\n  corpus %q",
					set.Profiles, refusal.Method, got, refusal.Message)
			}
		}
	}

	// The code table is keyed by the code's own name, so this asserts the
	// coordinator's constant really does carry the string a client branches on --
	// a constant renamed to a different value would be caught here.
	for name, code := range corpus.ErrorCodes {
		if name != code {
			t.Errorf("corpus error code %q maps to %q; the two must be the same string", name, code)
		}
	}
	for _, pair := range [][2]string{
		{sdk.CodeBadUserInput, corpus.ErrorCodes["BAD_USER_INPUT"]},
		{sdk.CodeRateLimited, corpus.ErrorCodes["RATE_LIMITED"]},
		{sdk.CodeForbidden, corpus.ErrorCodes["FORBIDDEN"]},
		{sdk.CodeUnauthenticated, corpus.ErrorCodes["UNAUTHENTICATED"]},
	} {
		if pair[0] != pair[1] {
			t.Errorf("Go SDK code %q, corpus %q", pair[0], pair[1])
		}
	}

	if sdk.KindHTTPAuth != corpus.NIP98.Kind {
		t.Errorf("Go SDK NIP-98 kind %d, corpus %d", sdk.KindHTTPAuth, corpus.NIP98.Kind)
	}
	if sdk.AuthorizationScheme != corpus.NIP98.AuthorizationScheme {
		t.Errorf("Go SDK scheme %q, corpus %q", sdk.AuthorizationScheme, corpus.NIP98.AuthorizationScheme)
	}
	if sdk.GrantTagName != corpus.NIP98.GrantTagName {
		t.Errorf("Go SDK grant tag %q, corpus %q", sdk.GrantTagName, corpus.NIP98.GrantTagName)
	}
	if int(sdk.MaxAuthEventAge/time.Second) != corpus.NIP98.MaxEventAgeSeconds {
		t.Errorf("Go SDK max age %s, corpus %ds", sdk.MaxAuthEventAge, corpus.NIP98.MaxEventAgeSeconds)
	}

	for _, limit := range corpus.RateLimitMessages {
		ext := (&graphql.Error{Code: graphql.CodeRateLimited, RetryAfter: secondsDuration(limit.Seconds)}).Extensions()
		if got, ok := ext["retry_after_seconds"].(int); !ok || got != limit.Seconds {
			t.Errorf("corpus said %ds, the service retry_after_seconds extension carried %v", limit.Seconds, ext["retry_after_seconds"])
		}
	}

	for _, entry := range corpus.Methods {
		info, ok := sdk.Method(entry.Method)
		if !ok {
			t.Errorf("the corpus names %s, the Go SDK does not", entry.Method)
			continue
		}
		if info.ServedByThisAPI() != entry.ServedByThisAPI {
			t.Errorf("%s: Go SDK served=%v, corpus served=%v",
				entry.Method, info.ServedByThisAPI(), entry.ServedByThisAPI)
		}
	}
}

// The documents the corpus carries must be exactly the documents the Go SDK
// sends, and every one of them must be valid against the published schema.
//
// The second half is what makes the first half worth carrying. A corpus of
// documents nobody validated would certify the TypeScript SDK against a
// possibly-wrong query; validating them here means a second-language client
// that reproduces these bytes is provably asking for fields the schema
// publishes.
func TestTheCertifiedDocumentsAreTheGoSDKsAndAreSchemaValid(t *testing.T) {
	corpus := buildCorpus(t)
	documents := sdk.AllDocuments()
	if len(corpus.Documents) != len(documents) {
		t.Fatalf("the corpus carries %d documents, the Go SDK sends %d", len(corpus.Documents), len(documents))
	}
	for name, document := range documents {
		if corpus.Documents[name] != document {
			t.Errorf("document %q differs between the corpus and the Go SDK", name)
		}
	}
	// Every document the corpus carries is validated against the real published
	// schema, with the same representative variables the SDK sends. Validating
	// without variables would be a weaker check that a document happens to parse;
	// the validator checks variable VALUES too, and that is where a document that
	// declared the wrong variable type is caught.
	server, err := graphql.NewServer(graphql.Dependencies{}, graphql.Config{})
	if err != nil {
		t.Fatal(err)
	}
	variables := documentVariables()
	for name, document := range corpus.Documents {
		values, described := variables[name]
		if !described {
			t.Errorf("certified document %q is exercised by no variable set, so it reaches the corpus unvalidated", name)
			continue
		}
		if errs := server.Schema().ValidateWithVariables(document, values); len(errs) != 0 {
			t.Errorf("certified document %q is not valid against the published schema: %v", name, errs)
		}
	}
}
