package graphql

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// recordingPublisher is the relay boundary. Every test below asserts against
// what reached it, because "this service must never publish a mutation it
// authored" is a statement about this boundary and nothing else.
type recordingPublisher struct {
	mu        sync.Mutex
	published []gonostr.Event
	results   []nip34.RelayPublishResult
	err       error
}

func (p *recordingPublisher) PublishSigned(_ context.Context, relays []string, event *gonostr.Event) ([]nip34.RelayPublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if event != nil {
		p.published = append(p.published, *event)
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.results != nil {
		return p.results, nil
	}
	results := make([]nip34.RelayPublishResult, 0, len(relays))
	for _, relay := range relays {
		results = append(results, nip34.RelayPublishResult{Relay: relay, OK: true})
	}
	return results, nil
}

func (p *recordingPublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.published)
}

// recordingDelegate stands in for the shared CLI mutation transport.
type recordingDelegate struct {
	mu      sync.Mutex
	calls   int
	signers []nip34.Signer
	events  []gonostr.Event
	result  cliapp.MutationResult
	err     error
}

func (d *recordingDelegate) ExecuteMutationWithResolvedSigner(_ context.Context, _ cliapp.MutationRequest, event *gonostr.Event, signer nip34.Signer) (cliapp.MutationResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	d.signers = append(d.signers, signer)
	if event != nil {
		d.events = append(d.events, *event)
	}
	return d.result, d.err
}

// brokerSigner is a remote signer that reports a fixed public key. It never
// sees a private key belonging to this service, which is the point.
type brokerSigner struct{ key gonostr.SecretKey }

func (s brokerSigner) SignEvent(_ context.Context, event *gonostr.Event) error {
	return event.Sign(s.key)
}

func (s brokerSigner) PublicKey(context.Context) (string, error) {
	return strings.ToLower(s.key.Public().Hex()), nil
}

type mutationFixture struct {
	*fixture
	publisher *recordingPublisher
	delegate  *recordingDelegate
	broker    *SignerBroker
	recipient string
	brokerKey gonostr.SecretKey
}

func newMutationFixture(t *testing.T) *mutationFixture {
	t.Helper()
	base := newFixture(t, false)
	m := &mutationFixture{
		fixture:   base,
		publisher: &recordingPublisher{},
		delegate:  &recordingDelegate{},
		recipient: strings.ToLower(fixtureSecretKey(41).Public().Hex()),
		brokerKey: fixtureSecretKey(42),
	}
	// The broker is bound to the reader, which is the principal every request
	// in these tests authenticates as.
	broker, err := NewSignerBroker([]BrokerConfig{{
		Name: "ci", RootPrincipal: fixtureReader,
		GrantReference: "30918:" + strings.Repeat("a", 64) + ":ci",
		BunkerURL:      "bunker://example",
	}}, func(context.Context, BrokerConfig) (nip34.Signer, error) {
		return brokerSigner{key: m.brokerKey}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	m.broker = broker

	server, err := NewServer(Dependencies{
		Store:            base.store,
		Reads:            taskfabric.ProjectedReadService{Handler: base.handler},
		MethodAuthorizer: base.authorizer,
		Authenticator:    base.server.deps.Authenticator,
		Mutations: MutationDependencies{
			Recipient: m.recipient, Relays: []string{"wss://relay.one", "wss://relay.two"},
			Publisher: m.publisher, Delegated: m.delegate, Broker: broker,
			Secrets: base.secrets,
		},
		Now: func() time.Time { return base.now },
	}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	m.server = server
	return m
}

const prepareDocument = `mutation($repository: String!, $method: String!, $params: JSON!) {
  prepareMutation(repository: $repository, method: $method, params: $params) {
    method recipient unsignedEvent unsignedEventDigest preparationToken expiresAt
    authorization { rootPrincipal grantId }
    signingInstructions { scheme kind }
  }
}`

func (m *mutationFixture) prepare(t *testing.T, method string, params map[string]any) map[string]any {
	t.Helper()
	data := m.execData(t, prepareDocument, map[string]any{
		"repository": m.repository, "method": method, "params": params,
	})
	return data["prepareMutation"].(map[string]any)
}

// jsonValue renders a Go value as the decoded JSON a GraphQL variable carries.
func jsonValue(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// signPrepared signs the returned rumor exactly as a third-party client would.
func signPrepared(t *testing.T, prepared map[string]any, key gonostr.SecretKey) gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(prepared["unsignedEvent"])
	if err != nil {
		t.Fatal(err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

const submitDocument = `mutation($repository: String!, $token: String!, $event: JSON!) {
  submitSignedMutation(repository: $repository, preparationToken: $token, signedEvent: $event) {
    method publishedEventId correlationId accepted partial
    relays { relay ok }
    authorization { rootPrincipal }
  }
}`

func (m *mutationFixture) submit(t *testing.T, token string, event gonostr.Event) ([]string, map[string]any) {
	t.Helper()
	ctx := WithRequestState(context.Background(), m.server.authorizerFor(m.identity), m.server.config.CostBudget, m.now)
	response := m.server.Exec(ctx, Request{Query: submitDocument, Variables: map[string]any{
		"repository": m.repository, "token": token, "event": jsonValue(t, event),
	}})
	codes := make([]string, 0, len(response.Errors))
	for _, queryError := range response.Errors {
		code, _ := queryError.Extensions["code"].(string)
		codes = append(codes, code+": "+queryError.Message)
	}
	if len(codes) != 0 {
		return codes, nil
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatal(err)
	}
	return nil, data["submitSignedMutation"].(map[string]any)
}

const delegateDocument = `mutation($repository: String!, $params: JSON!, $signer: String!) {
  executeDelegatedMutation(repository: $repository, method: "task/create", params: $params, signer: $signer) {
    acknowledged signerName signerPublicKey
    authorization { rootPrincipal }
  }
}`

func taskCreateParams() map[string]any {
	return map[string]any{"task_id": "task-9", "title": "from an integration"}
}

// prepareMutation returns the exact command the shared CLI transport would have
// built, unsigned, and reaches no relay.
//
// The three fields signing produces are absent because this service produces
// none of them: an event returned with an id or a pubkey would be one this
// service had given an identity to.
func TestPrepareMutationReturnsAnUnsignedCommandAndPublishesNothing(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())

	if prepared["method"].(string) != "task/create" {
		t.Fatalf("prepared method = %v", prepared["method"])
	}
	if prepared["recipient"].(string) != m.recipient {
		t.Fatalf("prepared recipient = %v; the caller must not choose it", prepared["recipient"])
	}
	unsigned := prepared["unsignedEvent"].(map[string]any)
	for _, produced := range []string{"id", "pubkey", "sig"} {
		if _, present := unsigned[produced]; present {
			t.Fatalf("the prepared command carries %q, which only signing produces", produced)
		}
	}
	if unsigned["kind"].(float64) != float64(nip34.KindContextVMIntent) {
		t.Fatalf("prepared kind = %v", unsigned["kind"])
	}
	if m.publisher.count() != 0 {
		t.Fatal("preparing a mutation contacted a relay")
	}
	if m.delegate.calls != 0 {
		t.Fatal("preparing a mutation entered the signing transport")
	}
	// The event the CLI would have built for the same operation is the same
	// event, so a third party signs precisely what a first-party client signs.
	native, err := cliapp.BuildMutationCommand("task-create", m.recipient, map[string]any{
		"task_id": "task-9", "title": "from an integration", "repo_addr": m.repository,
	}, m.now)
	if err != nil {
		t.Fatal(err)
	}
	nativeDigest, err := unsignedMutationDigest(native)
	if err != nil {
		t.Fatal(err)
	}
	if prepared["unsignedEventDigest"].(string) != nativeDigest {
		t.Fatal("the prepared command differs from the one the shared transport builds")
	}
}

// A client-signed command is forwarded unchanged. The published bytes are the
// caller's own, so the coordinator authorizes the caller's key and never this
// service's.
func TestSubmitSignedMutationForwardsTheCallersOwnBytes(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())
	signed := signPrepared(t, prepared, fixtureReaderKey)

	codes, result := m.submit(t, prepared["preparationToken"].(string), signed)
	if len(codes) != 0 {
		t.Fatalf("a correctly signed submission was refused: %v", codes)
	}
	if result["publishedEventId"].(string) != signed.ID.Hex() {
		t.Fatalf("published event = %v, want the caller's own %s", result["publishedEventId"], signed.ID.Hex())
	}
	if result["partial"].(bool) || result["accepted"].(float64) != 2 {
		t.Fatalf("publication result = %v", result)
	}
	if m.publisher.count() != 1 {
		t.Fatalf("the publisher was called %d times", m.publisher.count())
	}
	published := m.publisher.published[0]
	if published.ID != signed.ID || published.PubKey != signed.PubKey || published.Sig != signed.Sig {
		t.Fatal("the submitted event was altered or re-signed before publication")
	}
	if strings.EqualFold(published.PubKey.Hex(), m.recipient) {
		t.Fatal("the published command was signed by this service's recipient identity")
	}
}

// Every refusal below happens before a relay is contacted. A submission this
// service cannot fully correlate is a submission it must not turn into a
// durable public artifact.
func TestSubmitSignedMutationRefusesEveryUncorrelatedArtifact(t *testing.T) {
	build := func(t *testing.T) (*mutationFixture, map[string]any, gonostr.Event) {
		m := newMutationFixture(t)
		prepared := m.prepare(t, "task/create", taskCreateParams())
		return m, prepared, signPrepared(t, prepared, fixtureReaderKey)
	}
	cases := map[string]func(t *testing.T, m *mutationFixture, prepared map[string]any, signed gonostr.Event) (string, gonostr.Event){
		"unsigned event": func(_ *testing.T, _ *mutationFixture, prepared map[string]any, signed gonostr.Event) (string, gonostr.Event) {
			return prepared["preparationToken"].(string), gonostr.Event{
				Kind: signed.Kind, CreatedAt: signed.CreatedAt, Tags: signed.Tags, Content: signed.Content,
			}
		},
		"forged signature": func(_ *testing.T, _ *mutationFixture, prepared map[string]any, signed gonostr.Event) (string, gonostr.Event) {
			signed.Sig[0] ^= 0xff
			return prepared["preparationToken"].(string), signed
		},
		"tampered content": func(t *testing.T, _ *mutationFixture, prepared map[string]any, signed gonostr.Event) (string, gonostr.Event) {
			signed.Content = strings.Replace(signed.Content, "task-9", "task-8", 1)
			if err := signed.Sign(fixtureReaderKey); err != nil {
				t.Fatal(err)
			}
			return prepared["preparationToken"].(string), signed
		},
		"forged preparation token": func(_ *testing.T, _ *mutationFixture, _ map[string]any, signed gonostr.Event) (string, gonostr.Event) {
			return "eyJ2IjoiZm9yZ2VkIn0.AAAA", signed
		},
		"gift wrap": func(t *testing.T, _ *mutationFixture, prepared map[string]any, signed gonostr.Event) (string, gonostr.Event) {
			signed.Kind = 1059
			if err := signed.Sign(fixtureReaderKey); err != nil {
				t.Fatal(err)
			}
			return prepared["preparationToken"].(string), signed
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m, prepared, signed := build(t)
			token, event := mutate(t, m, prepared, signed)
			codes, _ := m.submit(t, token, event)
			if len(codes) == 0 {
				t.Fatal("an uncorrelated submission was accepted")
			}
			if m.publisher.count() != 0 {
				t.Fatalf("a refused submission reached a relay: %v", codes)
			}
		})
	}
}

// A preparation is not a capability. It expires, and it is bound to the
// principal it was issued to.
func TestPreparationTokensExpireAndBindTheirPrincipal(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())
	signed := signPrepared(t, prepared, fixtureReaderKey)
	token := prepared["preparationToken"].(string)

	// Expiry is checked against the request clock, not the caller's claim.
	m.now = m.now.Add(2 * DefaultPreparationTTL)
	codes, _ := m.submit(t, token, signed)
	if len(codes) == 0 {
		t.Fatal("an expired preparation was accepted")
	}
	m.now = m.now.Add(-2 * DefaultPreparationTTL)

	// A different principal cannot spend somebody else's preparation.
	m.authorizer.decision = taskfabric.MethodAuthorization{
		PresentedKey: fixtureStranger, RootPrincipal: fixtureStranger, Role: taskfabric.RoleAdmin,
	}
	m.identity = RequestIdentity{Mode: AuthModeNIP98, PresentedKey: fixtureStranger}
	codes, _ = m.submit(t, token, signed)
	if len(codes) == 0 {
		t.Fatal("a preparation issued to one principal was spent by another")
	}
	if m.publisher.count() != 0 {
		t.Fatal("a refused submission reached a relay")
	}
}

// Registry drift is refused at the contract boundary: an alias, a read method,
// and an unknown name are all things a client must not be invited to sign.
func TestPrepareMutationRefusesAnythingButACanonicalPublishableMethod(t *testing.T) {
	m := newMutationFixture(t)
	for name, method := range map[string]string{
		"alias":   "queue/dequeue",
		"read":    "task/list",
		"unknown": "task/nonesuch",
		"empty":   "",
	} {
		t.Run(name, func(t *testing.T) {
			codes := m.execErrors(t, prepareDocument, map[string]any{
				"repository": m.repository, "method": method, "params": taskCreateParams(),
			})
			if len(codes) == 0 {
				t.Fatal("a non-publishable method was prepared")
			}
		})
	}
}

// A parameter the method does not declare is one the coordinator reads nowhere:
// signed, published, acknowledged, and dropped. Catching it here means the
// caller learns before they sign rather than after the artifact is public.
func TestPrepareMutationValidatesTheDeclaredParameterSurface(t *testing.T) {
	m := newMutationFixture(t)
	for name, params := range map[string]map[string]any{
		"undeclared parameter": {"task_id": "task-9", "title": "x", "not_a_parameter": "y"},
		"missing required":     {"title": "x"},
		"repository mismatch":  {"task_id": "task-9", "title": "x", "repo_addr": "30617:other:repo"},
	} {
		t.Run(name, func(t *testing.T) {
			codes := m.execErrors(t, prepareDocument, map[string]any{
				"repository": m.repository, "method": "task/create", "params": params,
			})
			if len(codes) == 0 {
				t.Fatalf("%s was accepted", name)
			}
		})
	}
}

// No relay holding the command is a clean failure the caller may retry with the
// same artifact; some relay holding it is partial, and the event id is
// unchanged so the retry is the same command rather than a second one.
func TestSubmissionReportsRelayOutcomesHonestly(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())
	signed := signPrepared(t, prepared, fixtureReaderKey)
	m.publisher.results = []nip34.RelayPublishResult{
		{Relay: "wss://relay.one", OK: false, Error: "rate limited"},
		{Relay: "wss://relay.two", OK: false, Error: "rejected"},
	}
	codes, _ := m.submit(t, prepared["preparationToken"].(string), signed)
	if len(codes) != 1 || !strings.HasPrefix(codes[0], CodeUnavailable) {
		t.Fatalf("zero acceptances reported %v", codes)
	}

	partial := newMutationFixture(t)
	prepared = partial.prepare(t, "task/create", taskCreateParams())
	signed = signPrepared(t, prepared, fixtureReaderKey)
	partial.publisher.results = []nip34.RelayPublishResult{
		{Relay: "wss://relay.one", OK: true},
		{Relay: "wss://relay.two", OK: false, Error: "rejected"},
	}
	codes, result := partial.submit(t, prepared["preparationToken"].(string), signed)
	if len(codes) != 0 {
		t.Fatalf("a partial publication was reported as a failure: %v", codes)
	}
	if !result["partial"].(bool) || result["accepted"].(float64) != 1 {
		t.Fatalf("partial publication result = %v", result)
	}
	if result["publishedEventId"].(string) != signed.ID.Hex() {
		t.Fatal("a partial publication changed the event identity a retry would use")
	}
}

// The structural rule, asserted at the only boundary that can violate it: every
// event this service publishes was signed by somebody else.
func TestNothingPublishesAnUnsignedOrServiceAuthoredMutation(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())
	signed := signPrepared(t, prepared, fixtureReaderKey)
	if _, result := m.submit(t, prepared["preparationToken"].(string), signed); result == nil {
		t.Fatal("the well-formed submission was refused")
	}
	if m.publisher.count() != 1 {
		t.Fatalf("the publisher was reached %d times", m.publisher.count())
	}
	for _, event := range m.publisher.published {
		switch {
		case event.ID == gonostr.ZeroID || event.Sig == [64]byte{}:
			t.Fatal("an unsigned event was published")
		case !event.CheckID() || !event.VerifySignature():
			t.Fatal("an event with an invalid signature was published")
		case strings.EqualFold(event.PubKey.Hex(), m.recipient):
			t.Fatal("an event signed by this service's own configured identity was published")
		}
	}
	// The guard is structural rather than incidental: it refuses regardless of
	// which caller reached it.
	if _, _, err := publishSignedIntent(context.Background(), m.publisher,
		[]string{"wss://relay.one"}, &gonostr.Event{Kind: gonostr.Kind(nip34.KindContextVMIntent)}); err == nil {
		t.Fatal("the publication guard accepted an unsigned event")
	}
	if m.publisher.count() != 1 {
		t.Fatal("the publication guard reached the relay before refusing")
	}
}

// A document that would apply two mutations is refused before the first one is
// applied. Refusing the second mid-execution would leave the caller holding a
// half-applied pair.
func TestOneRootMutationFieldPerOperation(t *testing.T) {
	m := newMutationFixture(t)
	document := `mutation($repository: String!, $params: JSON!) {
  a: prepareMutation(repository: $repository, method: "task/create", params: $params) { method }
  b: prepareMutation(repository: $repository, method: "task/create", params: $params) { method }
}`
	codes := m.execErrors(t, document, map[string]any{
		"repository": m.repository, "params": taskCreateParams(),
	})
	if len(codes) != 1 || codes[0] != CodeBadUserInput {
		t.Fatalf("a two-mutation document produced %v", codes)
	}
	if m.publisher.count() != 0 || m.delegate.calls != 0 {
		t.Fatal("a refused multi-mutation document applied one of its fields")
	}
}

// The delegated flow signs only with a remote signer the authenticated
// principal has demonstrably delegated to, proven through the same grant chain
// every other request uses.
func TestDelegatedMutationRequiresABrokerBoundToTheAuthenticatedPrincipal(t *testing.T) {
	m := newMutationFixture(t)
	m.delegate.result = cliapp.MutationResult{
		RequestEventID: strings.Repeat("1", 64), PublishedEventID: strings.Repeat("2", 64),
		CorrelationID: "42", Acknowledged: true,
	}
	variables := map[string]any{"repository": m.repository, "params": taskCreateParams(), "signer": "ci"}
	data := m.execData(t, delegateDocument, variables)
	result := data["executeDelegatedMutation"].(map[string]any)
	if !result["acknowledged"].(bool) {
		t.Fatalf("delegated mutation = %v", result)
	}
	if result["signerPublicKey"].(string) != strings.ToLower(m.brokerKey.Public().Hex()) {
		t.Fatalf("signer public key = %v", result["signerPublicKey"])
	}
	if m.delegate.calls != 1 {
		t.Fatalf("the transport was entered %d times", m.delegate.calls)
	}
	// The broker's own key is checked exactly as a caller's key would be.
	brokerChecked := false
	for _, request := range m.authorizer.recordedRequests() {
		if strings.EqualFold(request.Signer, strings.ToLower(m.brokerKey.Public().Hex())) {
			brokerChecked = true
			if request.ExpectedRootPrincipal != fixtureReader {
				t.Fatalf("the broker key was checked against root %q", request.ExpectedRootPrincipal)
			}
			if request.GrantReference == "" {
				t.Fatal("the broker key was checked without its exact grant")
			}
		}
	}
	if !brokerChecked {
		t.Fatal("the broker's own key was never resolved against a grant")
	}

	// A broker bound to another principal is refused before its signer is even
	// opened.
	stranger := newMutationFixture(t)
	stranger.authorizer.decision = taskfabric.MethodAuthorization{
		PresentedKey: fixtureStranger, RootPrincipal: fixtureStranger, Role: taskfabric.RoleAdmin,
	}
	if codes := stranger.execErrors(t, delegateDocument, variables); len(codes) == 0 {
		t.Fatal("a broker bound to one principal signed for another")
	}
	if stranger.delegate.calls != 0 {
		t.Fatal("a refused delegation entered the signing transport")
	}

	// An unknown broker name selects nothing.
	unknown := map[string]any{"repository": m.repository, "params": taskCreateParams(), "signer": "nope"}
	if codes := m.execErrors(t, delegateDocument, unknown); len(codes) == 0 {
		t.Fatal("an unconfigured broker name was accepted")
	}
}

// A configured broker whose key does not resolve to the authenticated principal
// is refused: configuration is a claim, and only the grant chain is proof.
func TestDelegatedMutationRefusesABrokerKeyTheChainDoesNotCertify(t *testing.T) {
	m := newMutationFixture(t)
	m.authorizer.err = &taskfabric.AuthorizationError{Reason: "signed_grant_denied"}
	if codes := m.execErrors(t, delegateDocument, map[string]any{
		"repository": m.repository, "params": taskCreateParams(), "signer": "ci",
	}); len(codes) == 0 {
		t.Fatal("a denied grant still produced a delegated mutation")
	}
	if m.delegate.calls != 0 {
		t.Fatal("a denied delegation entered the signing transport")
	}
}

// A half-configured mutation surface is a startup failure rather than a runtime
// surprise at the moment a caller depends on it.
func TestMutationSurfaceConfigurationIsValidatedAtStartup(t *testing.T) {
	base := newFixture(t, false)
	secrets := base.secrets
	for name, deps := range map[string]MutationDependencies{
		"no recipient": {Secrets: secrets, Relays: []string{"wss://r"}, Publisher: &recordingPublisher{}},
		"no secret":    {Recipient: "abc", Relays: []string{"wss://r"}, Publisher: &recordingPublisher{}},
		"no relay":     {Recipient: "abc", Secrets: secrets, Publisher: &recordingPublisher{}},
		"no publisher": {Recipient: "abc", Secrets: secrets, Relays: []string{"wss://r"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewServer(Dependencies{Store: base.store, Mutations: deps}, Config{}); err == nil {
				t.Fatal("a half-configured mutation surface was accepted")
			}
		})
	}
	// A deployment configuring no mutation surface at all is valid: it serves
	// reads and publishes nothing.
	if _, err := NewServer(Dependencies{Store: base.store}, Config{}); err != nil {
		t.Fatalf("a read-only deployment was refused: %v", err)
	}
}

// The structural rule again, this time over the source rather than the
// behaviour: this package must contain no way to author a user mutation.
//
// A behavioural test proves the paths it exercises. This one proves there is no
// unexercised path: nothing here signs an event, and nothing here reaches the
// signing publisher, so a future edit that added either has to delete this test
// to land.
func TestThePackageContainsNoWayToAuthorAUserMutation(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := map[string]string{
		"SignEvent(":          "signing an event here would author a mutation on a caller's behalf",
		"gonostr.SecretKey":   "a secret key in this process would be a service signing key",
		".Publish(":           "the signing publisher signs before sending; only PublishSigned may be used",
		"NewPrivateKeySigner": "a private key in this process would be a service signing key",
		"ResolvePrivateKey":   "a private key in this process would be a service signing key",
	}
	inspected := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		inspected++
		for needle, reason := range forbidden {
			if strings.Contains(string(body), needle) {
				t.Errorf("%s references %q: %s", name, needle, reason)
			}
		}
	}
	if inspected == 0 {
		t.Fatal("no source file was inspected, so the rule proved nothing")
	}
}

// Submission authorizes against the parameters inside the signed command, not
// against the repository alone. Several methods resolve their authorization
// scope from a parameter, so authorizing without them would check a weaker
// question than the one being published.
func TestSubmissionAuthorizesAgainstTheCommandsOwnParameters(t *testing.T) {
	m := newMutationFixture(t)
	prepared := m.prepare(t, "task/create", taskCreateParams())
	signed := signPrepared(t, prepared, fixtureReaderKey)
	before := len(m.authorizer.recordedRequests())
	if codes, _ := m.submit(t, prepared["preparationToken"].(string), signed); len(codes) != 0 {
		t.Fatalf("submission failed: %v", codes)
	}
	recorded := m.authorizer.recordedRequests()
	if len(recorded) <= before {
		t.Fatal("submission asked no authorization question")
	}
	request := recorded[len(recorded)-1]
	if request.Method != "task/create" {
		t.Fatalf("submission authorized against %q", request.Method)
	}
	for _, name := range []string{"task_id", "title", "repo_addr"} {
		if _, present := request.Params[name]; !present {
			t.Fatalf("submission authorized without the command's own %q parameter", name)
		}
	}
	if request.Params["task_id"] != "task-9" {
		t.Fatalf("submission authorized against task %v", request.Params["task_id"])
	}
}
