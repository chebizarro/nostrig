package manifest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	testRepository = "30617:" + testOwner + ":manifest"
	testOwner      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testGrantID    = "3333333333333333333333333333333333333333333333333333333333333333"
)

var testNow = time.Unix(1_772_962_200, 0).UTC()

// fakeSigner stands in for a real keystore. It produces a well-formed event
// without any cryptography, which is exactly the seam a caller replaces.
func fakeSigner(t *testing.T) (Signer, *[]UnsignedEvent) {
	t.Helper()
	seen := &[]UnsignedEvent{}
	return func(_ context.Context, event UnsignedEvent) (SignedEvent, error) {
		*seen = append(*seen, event)
		body, err := json.Marshal(event)
		if err != nil {
			return SignedEvent{}, err
		}
		digest := sha256.Sum256(body)
		return SignedEvent{
			ID: hex.EncodeToString(digest[:]), PubKey: strings.Repeat("b", 64),
			Kind: event.Kind, CreatedAt: event.CreatedAt, Tags: event.Tags,
			Content: event.Content, Sig: strings.Repeat("c", 128),
		}, nil
	}, seen
}

func testCredential(t *testing.T, profiles ...ScopeProfile) (Credential, *[]UnsignedEvent) {
	t.Helper()
	if len(profiles) == 0 {
		profiles = []ScopeProfile{ScopeTaskRead}
	}
	signer, seen := fakeSigner(t)
	return Credential{
		Signer: signer, InstallationGrantEventID: testGrantID,
		Installation: Installation{Repository: testRepository, Profiles: profiles},
	}, seen
}

// hermeticService stands in for manifest-api. It records what it received and
// answers with whatever the test asked for.
type hermeticService struct {
	server   *httptest.Server
	lastAuth string
	lastBody []byte
	response string
	status   int
	requests int
}

func newHermeticService(t *testing.T) *hermeticService {
	t.Helper()
	service := &hermeticService{status: http.StatusOK, response: `{"data":{"tasks":{"nextCursor":"","tasks":[]}}}`}
	service.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		service.lastAuth = request.Header.Get("Authorization")
		service.lastBody = body
		service.requests++
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(service.status)
		_, _ = writer.Write([]byte(service.response))
	}))
	t.Cleanup(service.server.Close)
	return service
}

func (s *hermeticService) endpoint() string { return s.server.URL + "/graphql" }

func newTestClient(t *testing.T, service *hermeticService, profiles ...ScopeProfile) (*Client, *[]UnsignedEvent) {
	t.Helper()
	credential, seen := testCredential(t, profiles...)
	client, err := New(Config{
		Endpoint: service.endpoint(), Credential: credential,
		Now: func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, seen
}

// The signing round trip: the header carries a base64 kind-27235 event bound to
// this exact method, URL, body digest, and installation grant.
func TestNIP98HeaderBindsTheExactRequest(t *testing.T) {
	service := newHermeticService(t)
	client, seen := newTestClient(t, service)

	if _, err := client.Tasks(context.Background(), TasksInput{Repository: testRepository}); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 {
		t.Fatalf("the signer was called %d times", len(*seen))
	}
	scheme, encoded, found := strings.Cut(service.lastAuth, " ")
	if !found || scheme != AuthorizationScheme {
		t.Fatalf("Authorization = %q", service.lastAuth)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("header is not base64: %v", err)
	}
	var event SignedEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event.Kind != KindHTTPAuth {
		t.Fatalf("kind = %d", event.Kind)
	}
	if event.CreatedAt != testNow.Unix() {
		t.Fatalf("created_at = %d, want the send instant %d", event.CreatedAt, testNow.Unix())
	}
	tags := map[string]string{}
	for _, tag := range event.Tags {
		if len(tag) >= 2 {
			tags[tag[0]] = tag[1]
		}
	}
	if tags["method"] != "POST" {
		t.Fatalf("method tag = %q", tags["method"])
	}
	if tags["u"] != service.endpoint() {
		t.Fatalf("u tag = %q, want the exact endpoint %q", tags["u"], service.endpoint())
	}
	if tags[GrantTagName] != testGrantID {
		t.Fatalf("grant tag = %q; revoking the installation must revoke this credential", tags[GrantTagName])
	}
	digest := sha256.Sum256(service.lastBody)
	if tags["payload"] != hex.EncodeToString(digest[:]) {
		t.Fatalf("payload tag does not cover the body actually sent")
	}
}

// A signer that returns something other than what it was asked to sign is
// refused. It is the one part of this flow the SDK cannot verify by
// construction, so it is verified explicitly.
func TestASignerThatChangesTheEventIsRefused(t *testing.T) {
	service := newHermeticService(t)
	tampered := map[string]Signer{
		"changed instant": func(_ context.Context, event UnsignedEvent) (SignedEvent, error) {
			event.CreatedAt += 60
			return SignedEvent{ID: strings.Repeat("a", 64), PubKey: strings.Repeat("b", 64),
				Kind: event.Kind, CreatedAt: event.CreatedAt, Tags: event.Tags, Sig: strings.Repeat("c", 128)}, nil
		},
		"changed tags": func(_ context.Context, event UnsignedEvent) (SignedEvent, error) {
			tags := append([][]string(nil), event.Tags...)
			tags[0] = []string{"u", "https://evil.example/graphql"}
			return SignedEvent{ID: strings.Repeat("a", 64), PubKey: strings.Repeat("b", 64),
				Kind: event.Kind, CreatedAt: event.CreatedAt, Tags: tags, Sig: strings.Repeat("c", 128)}, nil
		},
		"malformed signature": func(_ context.Context, event UnsignedEvent) (SignedEvent, error) {
			return SignedEvent{ID: strings.Repeat("a", 64), PubKey: strings.Repeat("b", 64),
				Kind: event.Kind, CreatedAt: event.CreatedAt, Tags: event.Tags, Sig: "short"}, nil
		},
	}
	for name, signer := range tampered {
		t.Run(name, func(t *testing.T) {
			client, err := New(Config{
				Endpoint: service.endpoint(),
				Credential: Credential{
					Signer: signer, InstallationGrantEventID: testGrantID,
					Installation: Installation{Repository: testRepository, Profiles: []ScopeProfile{ScopeTaskRead}},
				},
				Now: func() time.Time { return testNow },
			})
			if err != nil {
				t.Fatal(err)
			}
			before := service.requests
			if _, err := client.Tasks(context.Background(), TasksInput{Repository: testRepository}); err == nil {
				t.Fatal("a tampered signature produced a request")
			}
			if service.requests != before {
				t.Fatal("a tampered signature reached the wire")
			}
		})
	}
}

// THE client-side fast-fail: a scope-exceeding call refuses with the
// coordinator's exact message BEFORE anything is signed or sent.
func TestScopeExceedingCallRefusesBeforeTheWire(t *testing.T) {
	service := newHermeticService(t)
	client, seen := newTestClient(t, service, ScopeTaskRead)

	_, err := client.Projects(context.Background(), ProjectsInput{Repository: testRepository})
	var scopeErr *ScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("a scope-exceeding call was not refused locally: %v", err)
	}
	if service.requests != 0 {
		t.Fatal("a scope-exceeding call reached the wire")
	}
	if len(*seen) != 0 {
		t.Fatal("a scope-exceeding call cost a signature")
	}
	admitted, _ := ScopeTaskRead.Methods()
	want := ScopeExceededMessage([]ScopeProfile{ScopeTaskRead}, MethodProjectList, admitted)
	if scopeErr.Error() != want {
		t.Fatalf("message = %q\nwant     %q", scopeErr.Error(), want)
	}
	// Every admitted method is named, so an integrator can see what it does hold.
	for _, method := range admitted {
		if !strings.Contains(scopeErr.Error(), method) {
			t.Fatalf("the refusal omits admitted method %s", method)
		}
	}
}

// The whole matrix: every profile admits exactly its own methods and refuses
// every other profile's, locally, without a round trip.
func TestScopeValidationMatrixMatchesTheContract(t *testing.T) {
	service := newHermeticService(t)
	for _, profile := range AllScopeProfiles() {
		methods, ok := profile.Methods()
		if !ok || len(methods) == 0 {
			t.Fatalf("profile %q admits nothing", profile)
		}
		installation := Installation{Repository: testRepository, Profiles: []ScopeProfile{profile}}
		for _, method := range methods {
			if err := installation.CheckMethod(method); err != nil {
				var unserved *UnservedMethodError
				if errors.As(err, &unserved) {
					// A method this API exposes no way to reach is a different
					// problem from a scope refusal, and is pinned separately.
					continue
				}
				t.Errorf("profile %q refused %s, which it admits: %v", profile, method, err)
			}
		}
		for _, other := range AllScopeProfiles() {
			if other == profile {
				continue
			}
			otherMethods, _ := other.Methods()
			for _, method := range otherMethods {
				if containsString(methods, method) {
					continue
				}
				err := installation.CheckMethod(method)
				var scopeErr *ScopeError
				if !errors.As(err, &scopeErr) {
					t.Errorf("profile %q admitted %s from profile %q: %v", profile, method, other, err)
				}
			}
		}
	}
	// An installation naming an unknown profile decides nothing.
	unknown := Installation{Repository: testRepository, Profiles: []ScopeProfile{"task:admin"}}
	if err := unknown.CheckMethod(MethodTaskGet); err == nil {
		t.Fatal("an unknown scope profile validated a call")
	}
	// And a client cannot even be built from one.
	if _, err := New(Config{
		Endpoint:   service.endpoint(),
		Credential: Credential{Signer: func(context.Context, UnsignedEvent) (SignedEvent, error) { return SignedEvent{}, nil }, InstallationGrantEventID: testGrantID, Installation: unknown},
	}); err == nil {
		t.Fatal("a client was built from an unknown scope profile")
	}
}

// A method the installation admits but the API serves no field for is its own
// error, because widening a scope profile would not fix it.
//
// No v1 scope profile can reach that state any more -- nostrig-rvzz closed the
// last gap, and TestEveryProfileMethodIsServedByThisAPI asserts the emptiness.
// The TYPE still has to stay distinct: it is the guard for the next profile that
// outruns the surface, and a guard nothing exercises is a guard that has already
// rotted. So the two refusals are compared directly here.
func TestAdmittedButUnservedMethodIsADistinctError(t *testing.T) {
	unserved := error(&UnservedMethodError{Method: MethodInboxList})
	var typed *UnservedMethodError
	if !errors.As(unserved, &typed) {
		t.Fatalf("err = %v, want an unserved-method error", unserved)
	}
	var scopeErr *ScopeError
	if errors.As(unserved, &scopeErr) {
		t.Fatal("an unserved method read as a scope refusal; widening a profile would not fix it")
	}
	if !strings.Contains(typed.Error(), MethodInboxList) {
		t.Fatalf("message = %q", typed.Error())
	}
	// And the converse: a scope refusal is not an unserved-method error, so an
	// integrator branching on one never silently catches the other.
	installation := Installation{Repository: testRepository, Profiles: []ScopeProfile{ScopeNotificationRead}}
	refused := installation.CheckMethod(MethodTaskList)
	if !errors.As(refused, &scopeErr) {
		t.Fatalf("err = %v, want a scope refusal", refused)
	}
	if errors.As(refused, &typed) {
		t.Fatal("a scope refusal read as an unserved method; a wider profile WOULD fix it")
	}
}

// A RATE_LIMITED response becomes a typed error carrying the retry hint, and
// the SDK does not retry.
func TestRateLimitedResponseIsATypedErrorAndIsNotRetried(t *testing.T) {
	service := newHermeticService(t)
	service.response = `{"errors":[{"message":"rate-limited, retry after 7s","extensions":{"code":"RATE_LIMITED","remediation":"retry after the stated interval","retry_after_seconds":7}}]}`
	client, _ := newTestClient(t, service)

	_, err := client.Tasks(context.Background(), TasksInput{Repository: testRepository})
	var limited *RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("err = %v, want a rate-limit error", err)
	}
	if limited.Code != CodeRateLimited {
		t.Fatalf("code = %q", limited.Code)
	}
	if limited.RetryAfter != 7*time.Second {
		t.Fatalf("retry after = %s, want 7s", limited.RetryAfter)
	}
	// Exactly one request: a silent retry would hide latency and amplify the
	// overload the limit exists to relieve.
	if service.requests != 1 {
		t.Fatalf("the SDK sent %d requests; it must not retry a rate limit on the caller's behalf", service.requests)
	}
	// It unwraps to the general API error, so a caller matching broadly still
	// sees it.
	var api *APIError
	if !errors.As(err, &api) || api.Code != CodeRateLimited {
		t.Fatal("a rate-limit error does not unwrap to an API error")
	}
}

func TestRetryAfterPrefersExtensionWithProseFallback(t *testing.T) {
	// The backoff is read from the retry_after_seconds extension first. A
	// reworded message with the extension present yields the interval from the
	// extension, so a modern server's wording is not machine surface.
	withHint := classify([]responseError{{
		Message:    "slow down, please",
		Extensions: map[string]any{"code": CodeRateLimited, "retry_after_seconds": float64(45)},
	}})
	var limited *RateLimitError
	if !errors.As(withHint, &limited) || limited.RetryAfter != 45*time.Second {
		t.Fatalf("structured hint: err = %v", withHint)
	}
	// TEMPORARY (nostrig-idfs): a server predating the extension carries the
	// hint only in the prose message, so a new SDK falls back to parsing it
	// rather than silently reporting no backoff. Remove this case together with
	// parseRetryAfterSeconds once no pre-extension server can be deployed.
	fallback := classify([]responseError{{
		Message:    "rate-limited, retry after 9s",
		Extensions: map[string]any{"code": CodeRateLimited},
	}})
	if !errors.As(fallback, &limited) || limited.RetryAfter != 9*time.Second {
		t.Fatalf("prose fallback: err = %v", fallback)
	}
	// With neither an extension nor a parseable message, there is no guess.
	none := classify([]responseError{{
		Message:    "slow down, please",
		Extensions: map[string]any{"code": CodeRateLimited},
	}})
	if !errors.As(none, &limited) || limited.RetryAfter != 0 {
		t.Fatalf("no hint: err = %v", none)
	}
}

// A forbidden refusal from the coordinator surfaces with its code and message
// intact, so the authority's wording reaches the caller unedited.
func TestCoordinatorRefusalsSurfaceWithTheirCode(t *testing.T) {
	service := newHermeticService(t)
	service.response = `{"errors":[{"message":"current grants do not admit this request: installed app is revoked","extensions":{"code":"FORBIDDEN"}}]}`
	client, _ := newTestClient(t, service)

	_, err := client.Tasks(context.Background(), TasksInput{Repository: testRepository})
	var api *APIError
	if !errors.As(err, &api) {
		t.Fatalf("err = %v", err)
	}
	if api.Code != CodeForbidden || !strings.Contains(api.Message, "is revoked") {
		t.Fatalf("error = %+v", api)
	}
	var limited *RateLimitError
	if errors.As(err, &limited) {
		t.Fatal("a denial read as a rate limit")
	}
}

// The mutation flow is two steps and the SDK never signs the command: prepare
// returns unsigned bytes, the caller signs, submit forwards them unchanged.
func TestMutationFlowIsPrepareThenSubmitAndNeverSignsForTheCaller(t *testing.T) {
	service := newHermeticService(t)
	service.response = `{"data":{"prepareMutation":{"preparationToken":"tok","unsignedEvent":{"kind":1900},"method":"task/comment-add","expiresAt":1}}}`
	client, seen := newTestClient(t, service, ScopeCommentWrite)

	response, err := client.PrepareMutation(context.Background(), testRepository, MethodTaskCommentAdd,
		map[string]any{"task_id": "task-1", "body": "from an integration"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(response.Data), "preparationToken") {
		t.Fatalf("data = %s", response.Data)
	}
	// One signature: the authorization header. The command itself is returned
	// unsigned for the caller to sign with a key this package never sees.
	if len(*seen) != 1 {
		t.Fatalf("the signer was called %d times; only the authorization header is signed here", len(*seen))
	}
	if (*seen)[0].Kind != KindHTTPAuth {
		t.Fatalf("the SDK signed a kind-%d event", (*seen)[0].Kind)
	}

	service.response = `{"data":{"submitSignedMutation":{"accepted":true,"eventId":"abc"}}}`
	if _, err := client.SubmitSignedMutation(context.Background(), testRepository, MethodTaskCommentAdd, "tok",
		json.RawMessage(`{"kind":1900,"sig":"deadbeef"}`)); err != nil {
		t.Fatal(err)
	}
	// A write outside the installed profiles never reaches the wire, at either
	// step of the flow.
	before := service.requests
	if _, err := client.PrepareMutation(context.Background(), testRepository, MethodTaskDelete, nil); err == nil {
		t.Fatal("a write outside the installed profiles was prepared")
	}
	if _, err := client.SubmitSignedMutation(context.Background(), testRepository, MethodTaskDelete, "tok", json.RawMessage(`{}`)); err == nil {
		t.Fatal("a write outside the installed profiles was submitted")
	}
	if service.requests != before {
		t.Fatal("a scope-exceeding write reached the wire")
	}
}

// A request that declares no method is refused: the fast-fail check would
// otherwise be optional, and an optional check is one nobody runs.
func TestARawRequestMustDeclareItsMethod(t *testing.T) {
	service := newHermeticService(t)
	client, _ := newTestClient(t, service)
	if _, err := client.Do(context.Background(), Request{Query: `{ __typename }`}); err == nil {
		t.Fatal("a request with no declared method was sent")
	}
	if service.requests != 0 {
		t.Fatal("an undeclared request reached the wire")
	}
}

// Configuration that cannot produce a valid request is refused at construction.
func TestClientRefusesUnusableConfiguration(t *testing.T) {
	service := newHermeticService(t)
	credential, _ := testCredential(t)
	cases := map[string]Config{
		"no endpoint":   {Credential: credential},
		"no signer":     {Endpoint: service.endpoint(), Credential: Credential{InstallationGrantEventID: testGrantID, Installation: credential.Installation}},
		"no grant":      {Endpoint: service.endpoint(), Credential: Credential{Signer: credential.Signer, Installation: credential.Installation}},
		"no repository": {Endpoint: service.endpoint(), Credential: Credential{Signer: credential.Signer, InstallationGrantEventID: testGrantID, Installation: Installation{Profiles: []ScopeProfile{ScopeTaskRead}}}},
		"no profile":    {Endpoint: service.endpoint(), Credential: Credential{Signer: credential.Signer, InstallationGrantEventID: testGrantID, Installation: Installation{Repository: testRepository}}},
	}
	for name, config := range cases {
		if _, err := New(config); err == nil {
			t.Errorf("%s produced a client", name)
		}
	}
}

// EVERY method a v1 scope profile admits must be one this API serves.
//
// This assertion used to be its own inverse: it PINNED a known gap, in which the
// whole notification:read profile and four of project:read's six methods had no
// GraphQL field, so an app installed with either authorized perfectly and found
// nothing to call. That was nostrig-rvzz, and this SDK is how it was found --
// which is exactly what the fast-fail check is for. The gap is closed, and the
// test now forbids it rather than listing it.
//
// The check runs against the GENERATED contract, so it fails the build if the
// coordinator ever adds a method to a profile without adding a field for it.
func TestEveryProfileMethodIsServedByThisAPI(t *testing.T) {
	unserved := map[ScopeProfile][]string{}
	for _, profile := range AllScopeProfiles() {
		methods, _ := profile.Methods()
		for _, method := range methods {
			info, ok := Method(method)
			if !ok {
				t.Fatalf("profile %q names %s, which the contract does not describe", profile, method)
			}
			if !info.ServedByThisAPI() {
				unserved[profile] = append(unserved[profile], method)
			}
		}
	}
	if len(unserved) != 0 {
		t.Fatalf("an installed app can hold these scopes and find nothing to call: %v", unserved)
	}
	// A read profile is served by a query field and a write profile by
	// prepareMutation. Both routes are asserted rather than assumed, because
	// "served" collapsing into "is a mutation" would let a read method pass this
	// test by being misdeclared.
	for _, profile := range []ScopeProfile{ScopeTaskRead, ScopeProjectRead, ScopeNotificationRead} {
		methods, _ := profile.Methods()
		for _, method := range methods {
			info, _ := Method(method)
			if len(info.GraphQLFields) == 0 {
				t.Errorf("read method %s in profile %q has no query field", method, profile)
			}
		}
	}
	for _, profile := range []ScopeProfile{ScopeTaskWrite, ScopeProjectWrite, ScopeCommentWrite} {
		methods, _ := profile.Methods()
		for _, method := range methods {
			info, _ := Method(method)
			if info.Mutation == "" {
				t.Errorf("write method %s in profile %q declares no mutation", method, profile)
			}
			if len(info.GraphQLFields) != 0 {
				t.Errorf("write method %s in profile %q grew a query field; writes go through prepareMutation",
					method, profile)
			}
		}
	}
}

// Every method constant the generator emits must describe a method the
// published contract actually names.
func TestGeneratedMethodTableAgreesWithTheProfileTable(t *testing.T) {
	for _, profile := range AllScopeProfiles() {
		methods, ok := profile.Methods()
		if !ok {
			t.Fatalf("profile %q has no method set", profile)
		}
		for _, method := range methods {
			info, known := Method(method)
			if !known {
				t.Errorf("profile %q admits %s, which the method table does not describe", profile, method)
				continue
			}
			found := false
			for _, candidate := range info.ScopeProfiles {
				if candidate == profile {
					found = true
				}
			}
			if !found {
				t.Errorf("%s is in profile %q but its own entry does not say so", method, profile)
			}
		}
	}
	// The returned method set is a copy; mutating it must not change what a
	// later validation means.
	methods, _ := ScopeTaskRead.Methods()
	methods[0] = "task/purge"
	again, _ := ScopeTaskRead.Methods()
	if again[0] == "task/purge" {
		t.Fatal("the profile table leaked its backing slice")
	}
}
