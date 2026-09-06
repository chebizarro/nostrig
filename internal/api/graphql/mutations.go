package graphql

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Mutation-request bounds. A signed request is a durable public artifact, so
// the shape a client is invited to sign is bounded before it is built rather
// than after it is published.
const (
	// MaxMutationParamKeys bounds the parameter object.
	MaxMutationParamKeys = 64
	// MaxMutationParamDepth bounds nesting.
	MaxMutationParamDepth = 16
	// MaxMutationParamBytes bounds the canonical encoded parameters.
	MaxMutationParamBytes = 64 << 10
	// DefaultPreparationTTL is how long a preparation remains submittable.
	DefaultPreparationTTL = 5 * time.Minute
	// DefaultDelegatedTimeout bounds one delegated mutation end to end.
	DefaultDelegatedTimeout = 30 * time.Second
	// MaxDelegatedTimeout is the ceiling a caller may request.
	MaxDelegatedTimeout = 120 * time.Second
	// preparationTokenVersion is the only version this build accepts.
	preparationTokenVersion = "manifest.api.preparation.v1"
	// costMutation is the fixed cost of one mutation field.
	costMutation = 50
)

// MutationPublisher forwards an already-signed event. It is deliberately the
// narrow `PublishSigned` surface and not the signing publisher: a facade that
// could sign an event on a user's behalf is a facade that can author mutations
// nobody agreed to.
type MutationPublisher interface {
	PublishSigned(ctx context.Context, relays []string, event *gonostr.Event) ([]nip34.RelayPublishResult, error)
}

// DelegatedMutationExecutor is the shared CLI mutation transport, entered with
// a signer this service has already selected and proven.
type DelegatedMutationExecutor interface {
	ExecuteMutationWithResolvedSigner(context.Context, cliapp.MutationRequest, *gonostr.Event, nip34.Signer) (cliapp.MutationResult, error)
}

// MutationDependencies are the process-external seams of the mutation surface.
type MutationDependencies struct {
	// Recipient is the coordinator this service prepares commands for. It is
	// configuration, never a caller argument: a caller choosing the recipient
	// would be choosing which coordinator authorizes their mutation.
	Recipient string
	Relays    []string
	Publisher MutationPublisher
	Delegated DelegatedMutationExecutor
	Broker    *SignerBroker
	Secrets   *SecretKeyring
	// PreparationTTL may narrow DefaultPreparationTTL; it never widens it.
	PreparationTTL   time.Duration
	DelegatedTimeout time.Duration
}

func (d MutationDependencies) preparationTTL() time.Duration {
	if d.PreparationTTL <= 0 || d.PreparationTTL > DefaultPreparationTTL {
		return DefaultPreparationTTL
	}
	return d.PreparationTTL
}

func (d MutationDependencies) delegatedTimeout(requested time.Duration) time.Duration {
	timeout := requested
	if timeout <= 0 {
		timeout = d.DelegatedTimeout
	}
	if timeout <= 0 {
		timeout = DefaultDelegatedTimeout
	}
	if timeout > MaxDelegatedTimeout {
		timeout = MaxDelegatedTimeout
	}
	return timeout
}

// preparationClaims is the exact binding a preparation token carries.
//
// Every field is something a submission must still be true of. A token that
// bound fewer of them would be a token that could be presented alongside a
// different event, a different method, or by a different principal.
type preparationClaims struct {
	Version       string `json:"v"`
	Method        string `json:"method"`
	Repository    string `json:"repository"`
	Recipient     string `json:"recipient"`
	EventDigest   string `json:"event_digest"`
	RootPrincipal string `json:"root_principal"`
	GrantID       string `json:"grant_id"`
	IssuedAt      int64  `json:"issued_at"`
	ExpiresAt     int64  `json:"expires_at"`
}

// ---------------------------------------------------------------- resolvers

type prepareMutationArgs struct {
	Repository string
	Method     string
	Params     JSON
}

// PrepareMutation returns the exact unsigned command a client must sign.
//
// It signs nothing, wraps nothing, and publishes nothing. The event returned is
// the one the shared CLI transport would have built for the same operation, so
// a third party signs precisely what a first-party client would have signed --
// and the coordinator that receives it cannot tell, and must not be able to
// tell, that an HTTP facade was involved.
func (r *queryResolver) PrepareMutation(ctx context.Context, args prepareMutationArgs) (PreparedMutationV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return PreparedMutationV1{}, err
	}
	if state.probing("prepareMutation", true) {
		return PreparedMutationV1{}, errProbeOnly
	}
	if err := state.cost.charge(costMutation); err != nil {
		return PreparedMutationV1{}, err
	}
	deps := r.deps.Mutations
	if deps.Secrets == nil {
		return PreparedMutationV1{}, apiError(CodeUnavailable, "this deployment cannot prepare mutations")
	}
	repository := strings.TrimSpace(args.Repository)
	descriptor, params, err := prepareMutationInput(args.Method, args.Params, repository)
	if err != nil {
		return PreparedMutationV1{}, err
	}
	recipient := strings.ToLower(strings.TrimSpace(deps.Recipient))
	if recipient == "" {
		return PreparedMutationV1{}, apiError(CodeUnavailable, "this deployment names no coordinator recipient")
	}
	authorization, err := r.authorizeMutation(ctx, descriptor.Name, repository, params)
	if err != nil {
		return PreparedMutationV1{}, err
	}
	now := state.now
	event, err := cliapp.BuildMutationCommand(descriptor.CLIOperation, recipient, params, now)
	if err != nil {
		return PreparedMutationV1{}, classify(err)
	}
	if event.ID != gonostr.ZeroID || event.PubKey != (gonostr.PubKey{}) || event.Sig != [64]byte{} {
		// The builder returns an unsigned rumor. Returning anything else would
		// mean this service had produced an identity for the caller's mutation.
		return PreparedMutationV1{}, apiError(CodeInternal, "the prepared command is not unsigned")
	}
	digest, err := unsignedMutationDigest(event)
	if err != nil {
		return PreparedMutationV1{}, err
	}
	claims := preparationClaims{
		Version: preparationTokenVersion, Method: descriptor.Name, Repository: repository,
		Recipient: recipient, EventDigest: digest, RootPrincipal: authorization.RootPrincipal,
		GrantID: authorization.GrantID, IssuedAt: now.Unix(),
		ExpiresAt: now.Add(deps.preparationTTL()).Unix(),
	}
	token, err := deps.Secrets.encodePreparation(claims)
	if err != nil {
		return PreparedMutationV1{}, err
	}
	encoded, err := newJSON(unsignedEventPayload(event))
	if err != nil {
		return PreparedMutationV1{}, err
	}
	return PreparedMutationV1{
		Method: descriptor.Name, Repository: repository, Recipient: recipient,
		UnsignedEvent: encoded, UnsignedEventDigest: digest,
		PreparationToken: token, ExpiresAt: Long(claims.ExpiresAt),
		SigningInstructions: signingInstructions(),
		Authorization:       mutationAuthorizationFrom(authorization),
	}, nil
}

type submitSignedMutationArgs struct {
	Repository       string
	PreparationToken string
	SignedEvent      JSON
}

// SubmitSignedMutation forwards a client-signed command to the relays.
//
// It verifies the signature and every correlation fact before contacting a
// relay, and it never re-signs: the bytes published are the caller's own signed
// bytes, so the coordinator authorizes the caller's key and not this service's.
func (r *queryResolver) SubmitSignedMutation(ctx context.Context, args submitSignedMutationArgs) (SubmittedMutationV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	if state.probing("submitSignedMutation", true) {
		return SubmittedMutationV1{}, errProbeOnly
	}
	if err := state.cost.charge(costMutation); err != nil {
		return SubmittedMutationV1{}, err
	}
	deps := r.deps.Mutations
	if deps.Secrets == nil || deps.Publisher == nil {
		return SubmittedMutationV1{}, apiError(CodeUnavailable, "this deployment cannot submit mutations")
	}
	relays := cliapp.CleanStrings(deps.Relays)
	if len(relays) == 0 {
		return SubmittedMutationV1{}, apiError(CodeUnavailable, "this deployment configures no relay")
	}
	repository := strings.TrimSpace(args.Repository)
	claims, err := deps.Secrets.decodePreparation(args.PreparationToken, state.now)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	if claims.Repository != repository {
		return SubmittedMutationV1{}, badInput("this preparation was issued for another repository")
	}
	event, err := decodeSignedEvent(args.SignedEvent)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	descriptor, ok := canonicalMutationDescriptor(claims.Method)
	if !ok {
		return SubmittedMutationV1{}, badInput("this preparation names a method this build does not publish")
	}
	// Authorization runs against the parameters actually inside the signed
	// command, not against the repository alone. Several methods resolve their
	// authorization scope from a parameter -- the team a view names, the project
	// a command acts on -- so authorizing without them would check a weaker
	// question than the one being published.
	submitted, err := submittedMutationParams(event, repository)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	// The current identity is re-authorized before anything is published. A
	// preparation is not a capability: a grant revoked between preparing and
	// submitting must stop the submission.
	authorization, err := r.authorizeMutation(ctx, descriptor.Name, repository, submitted)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	if !strings.EqualFold(authorization.RootPrincipal, claims.RootPrincipal) {
		return SubmittedMutationV1{}, apiError(CodeForbidden,
			"this preparation was issued to a different principal")
	}
	if claims.GrantID != "" && authorization.GrantID != "" && authorization.GrantID != claims.GrantID {
		return SubmittedMutationV1{}, apiError(CodeForbidden,
			"the grant that authorized this preparation is no longer the one in force")
	}
	if err := correlateSignedMutation(event, claims); err != nil {
		return SubmittedMutationV1{}, err
	}
	results, accepted, err := publishSignedIntent(ctx, deps.Publisher, relays, event)
	if err != nil {
		return SubmittedMutationV1{}, err
	}
	correlation, _ := contextVMCorrelationID(event)
	return SubmittedMutationV1{
		Method: descriptor.Name, Repository: repository,
		PublishedEventID: event.ID.Hex(), CorrelationID: correlation,
		Accepted: int32(accepted), Partial: accepted < len(results),
		Relays: results, Authorization: mutationAuthorizationFrom(authorization),
	}, nil
}

type executeDelegatedMutationArgs struct {
	Repository     string
	Method         string
	Params         JSON
	Signer         string
	TimeoutSeconds int32
}

// ExecuteDelegatedMutation signs one command with an explicitly selected remote
// signer that belongs to the authenticated principal.
//
// The signer is chosen by name, but the name authorizes nothing: the broker
// must be bound to the authenticated principal, and the broker's own public key
// must independently resolve -- through the same grant chain every other request
// uses -- to that principal with authority for this exact method. Only then is
// the shared mutation transport entered.
func (r *queryResolver) ExecuteDelegatedMutation(ctx context.Context, args executeDelegatedMutationArgs) (DelegatedMutationV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return DelegatedMutationV1{}, err
	}
	if state.probing("executeDelegatedMutation", true) {
		return DelegatedMutationV1{}, errProbeOnly
	}
	if err := state.cost.charge(costMutation); err != nil {
		return DelegatedMutationV1{}, err
	}
	deps := r.deps.Mutations
	if deps.Delegated == nil || deps.Broker == nil {
		return DelegatedMutationV1{}, apiError(CodeUnavailable, "this deployment configures no delegated signer")
	}
	relays := cliapp.CleanStrings(deps.Relays)
	if len(relays) == 0 {
		return DelegatedMutationV1{}, apiError(CodeUnavailable, "this deployment configures no relay")
	}
	recipient := strings.ToLower(strings.TrimSpace(deps.Recipient))
	if recipient == "" {
		return DelegatedMutationV1{}, apiError(CodeUnavailable, "this deployment names no coordinator recipient")
	}
	repository := strings.TrimSpace(args.Repository)
	descriptor, params, err := prepareMutationInput(args.Method, args.Params, repository)
	if err != nil {
		return DelegatedMutationV1{}, err
	}
	authorization, err := r.authorizeMutation(ctx, descriptor.Name, repository, params)
	if err != nil {
		return DelegatedMutationV1{}, err
	}
	session, err := deps.Broker.Select(ctx, args.Signer, authorization.RootPrincipal, repository)
	if err != nil {
		return DelegatedMutationV1{}, err
	}
	// The broker's own key is checked exactly as a caller's key would be. A
	// configuration file saying a key belongs to a principal is a claim; the
	// grant chain saying so is the proof, and only the proof is accepted.
	brokerAuthorization, err := r.authorizeBrokerKey(ctx, session, descriptor.Name, repository, params, authorization.RootPrincipal)
	if err != nil {
		return DelegatedMutationV1{}, err
	}
	request := cliapp.MutationRequest{
		CLIOperation: descriptor.CLIOperation, Params: params, Recipient: recipient,
		Relays: relays, Timeout: deps.delegatedTimeout(time.Duration(args.TimeoutSeconds) * time.Second),
		Now: func() time.Time { return state.now },
	}
	event, err := cliapp.BuildMutationCommand(descriptor.CLIOperation, recipient, params, state.now)
	if err != nil {
		return DelegatedMutationV1{}, classify(err)
	}
	result, executeErr := deps.Delegated.ExecuteMutationWithResolvedSigner(ctx, request, event, session.Signer)
	answer := DelegatedMutationV1{
		Method: descriptor.Name, Repository: repository,
		RequestEventID: result.RequestEventID, PublishedEventID: result.PublishedEventID,
		CorrelationID: result.CorrelationID, Acknowledged: result.Acknowledged,
		Ambiguous: result.Ambiguous, SignerPublicKey: session.PublicKey,
		SignerName: session.Name, ErrorCode: int32(result.ErrorCode),
		Authorization: mutationAuthorizationFrom(brokerAuthorization),
	}
	if len(result.Result) != 0 {
		answer.Result = JSON{Raw: append(json.RawMessage(nil), result.Result...)}
	}
	if executeErr != nil {
		// The result is returned rather than discarded: a timeout after relay
		// acceptance is ambiguous, and the request identifiers are the only way
		// an operator can reconcile it.
		answer.Error = safeMutationError(executeErr, result)
		return answer, nil
	}
	answer.Error = result.Error
	return answer, nil
}

// ------------------------------------------------------------------ helpers

// authorizeMutation resolves authority for one mutation method.
func (r *queryResolver) authorizeMutation(ctx context.Context, method, repository string, params map[string]any) (Authorization, error) {
	if strings.TrimSpace(repository) == "" {
		return Authorization{}, badInput("repository is required")
	}
	state, err := requestFrom(ctx)
	if err != nil {
		return Authorization{}, err
	}
	authorization, err := state.authorizer.Authorize(ctx, AuthorizationRequest{
		Method: method, Repository: repository, Params: params,
	})
	if err != nil {
		return Authorization{}, classify(err)
	}
	if strings.TrimSpace(authorization.RootPrincipal) == "" {
		return Authorization{}, apiError(CodeIncompleteAuthorization,
			"the authorizer resolved no root principal for this request")
	}
	return authorization, nil
}

// authorizeBrokerKey proves the broker's signing key is one the authenticated
// principal actually delegated to, with authority for this method.
//
// It deliberately consults no rate limiter. This is a SECOND authorization
// inside a request whose caller was already authorized -- and therefore already
// charged -- so spending a second token here would bill one request twice. The
// key being checked is an operator-configured NIP-46 signer, never an
// installation.
func (r *queryResolver) authorizeBrokerKey(ctx context.Context, session BrokerSession, method, repository string, params map[string]any, rootPrincipal string) (Authorization, error) {
	if r.deps.MethodAuthorizer == nil {
		return Authorization{}, apiError(CodeUnavailable, "this deployment cannot verify a delegated signer")
	}
	decision, err := r.deps.MethodAuthorizer.AuthorizeMethod(ctx, taskfabric.MethodAuthorizationRequest{
		Signer:                session.PublicKey,
		ExpectedRootPrincipal: rootPrincipal,
		Repository:            repository,
		Method:                method,
		Params:                params,
		GrantReference:        session.GrantReference,
		CommandAt:             time.Now().UTC(),
	})
	if err != nil {
		return Authorization{}, classifyAuthorization(err)
	}
	if !strings.EqualFold(decision.RootPrincipal, rootPrincipal) {
		return Authorization{}, apiError(CodeForbidden,
			"the delegated signer does not resolve to the authenticated principal")
	}
	return Authorization{
		PresentedKey: decision.PresentedKey, RootPrincipal: decision.RootPrincipal,
		DelegatedKey: decision.DelegatedKey, GrantID: decision.GrantID,
		ChainDigest: decision.ChainDigest, PolicyRevision: decision.PolicyRevision,
		Generation: decision.Generation, Team: decision.Team, Project: decision.Project,
		ProjectScopes: append([]string(nil), decision.ProjectScopes...), TaskScopes: append([]string(nil), decision.TaskScopes...),
		Role: string(decision.Role),
	}, nil
}

// prepareMutationInput validates the method and the parameter object a caller
// asked to have prepared.
func prepareMutationInput(method string, params JSON, repository string) (taskfabric.MethodDescriptor, map[string]any, error) {
	if strings.TrimSpace(repository) == "" {
		return taskfabric.MethodDescriptor{}, nil, badInput("repository is required")
	}
	descriptor, ok := canonicalMutationDescriptor(method)
	if !ok {
		return taskfabric.MethodDescriptor{}, nil, badInput(
			"%q is not a canonical publishable method; see mutationCatalog", strings.TrimSpace(method))
	}
	decoded, err := decodeMutationParams(params)
	if err != nil {
		return taskfabric.MethodDescriptor{}, nil, err
	}
	if existing := strings.TrimSpace(fmt.Sprint(decoded["repo_addr"])); existing != "" && existing != "<nil>" && existing != repository {
		// A caller naming one repository in the field and another in the
		// parameters is asking for a command authorized against one and
		// executed against the other.
		return taskfabric.MethodDescriptor{}, nil, badInput("repo_addr must match the requested repository")
	}
	decoded["repo_addr"] = repository
	if err := validateDeclaredMutationParams(descriptor, decoded); err != nil {
		return taskfabric.MethodDescriptor{}, nil, err
	}
	return descriptor, decoded, nil
}

// canonicalMutationDescriptor accepts only a canonical publishable method. An
// alias is refused because a grant scope may only name canonical methods, and a
// non-mutating method is refused because signing a read would produce a durable
// public artifact that changes nothing.
func canonicalMutationDescriptor(method string) (taskfabric.MethodDescriptor, bool) {
	method = strings.TrimSpace(method)
	if !taskfabric.CanonicalMethodName(method) {
		return taskfabric.MethodDescriptor{}, false
	}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Name != method {
			continue
		}
		if descriptor.Mutation == taskfabric.MutationNone || strings.TrimSpace(descriptor.CLIOperation) == "" {
			return taskfabric.MethodDescriptor{}, false
		}
		return descriptor, true
	}
	return taskfabric.MethodDescriptor{}, false
}

func decodeMutationParams(params JSON) (map[string]any, error) {
	raw := params.Raw
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}
	if len(raw) > MaxMutationParamBytes {
		return nil, badInput("mutation parameters exceed the %d byte maximum", MaxMutationParamBytes)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, badInput("mutation parameters must be a JSON object")
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	if len(decoded) > MaxMutationParamKeys {
		return nil, badInput("mutation parameters declare more than %d keys", MaxMutationParamKeys)
	}
	if depth := jsonDepth(decoded, 1); depth > MaxMutationParamDepth {
		return nil, badInput("mutation parameters nest deeper than %d levels", MaxMutationParamDepth)
	}
	return decoded, nil
}

// validateDeclaredMutationParams refuses a parameter the method does not
// declare, and a required one the caller omitted.
//
// An undeclared parameter is one the coordinator reads nowhere: signed,
// published, acknowledged, and dropped. Catching it here means the caller
// learns before they sign rather than after the artifact is public.
func validateDeclaredMutationParams(descriptor taskfabric.MethodDescriptor, params map[string]any) error {
	declared := make(map[string]struct{}, len(descriptor.Parameters.Required)+len(descriptor.Parameters.Optional))
	for _, name := range descriptor.Parameters.Required {
		declared[name] = struct{}{}
	}
	for _, name := range descriptor.Parameters.Optional {
		declared[name] = struct{}{}
	}
	unknown := make([]string, 0, 4)
	for name := range params {
		if _, ok := declared[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) != 0 {
		sort.Strings(unknown)
		return badInput("%s does not declare parameter(s) %s", descriptor.Name, strings.Join(unknown, ", "))
	}
	missing := make([]string, 0, 4)
	for _, name := range descriptor.Parameters.Required {
		value, present := params[name]
		if !present || value == nil {
			missing = append(missing, name)
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		return badInput("%s requires parameter(s) %s", descriptor.Name, strings.Join(missing, ", "))
	}
	return nil
}

func jsonDepth(value any, depth int) int {
	switch typed := value.(type) {
	case map[string]any:
		deepest := depth
		for _, item := range typed {
			if candidate := jsonDepth(item, depth+1); candidate > deepest {
				deepest = candidate
			}
		}
		return deepest
	case []any:
		deepest := depth
		for _, item := range typed {
			if candidate := jsonDepth(item, depth+1); candidate > deepest {
				deepest = candidate
			}
		}
		return deepest
	default:
		return depth
	}
}

// unsignedEventPayload is the exact rumor a client must sign, rendered without
// the three fields signing produces.
func unsignedEventPayload(event *gonostr.Event) map[string]any {
	tags := make([][]string, 0, len(event.Tags))
	for _, tag := range event.Tags {
		tags = append(tags, append([]string(nil), tag...))
	}
	return map[string]any{
		"kind": int(event.Kind), "created_at": int64(event.CreatedAt),
		"tags": tags, "content": event.Content,
	}
}

// unsignedMutationDigest identifies the command independently of who signs it.
//
// It covers exactly the fields signing does not change, so the digest computed
// before signing and the digest recomputed from the signed event are the same
// value. Including the pubkey or the id would make the binding unverifiable at
// submission; excluding any of these would let a caller sign a different
// command than the one that was authorized.
func unsignedMutationDigest(event *gonostr.Event) (string, error) {
	body, err := json.Marshal(unsignedEventPayload(event))
	if err != nil {
		return "", classify(err)
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", classify(err)
	}
	return indexstore.DigestBytes(canonical), nil
}

func decodeSignedEvent(raw JSON) (*gonostr.Event, error) {
	if len(raw.Raw) == 0 || string(raw.Raw) == "null" {
		return nil, badInput("a signed event is required")
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw.Raw, &event); err != nil {
		return nil, badInput("the submitted value is not a Nostr event")
	}
	return &event, nil
}

// correlateSignedMutation proves the submitted event is the prepared command,
// signed and otherwise unchanged.
func correlateSignedMutation(event *gonostr.Event, claims preparationClaims) error {
	if event.Kind != gonostr.Kind(nip34.KindContextVMIntent) {
		// A gift wrap cannot be correlated without the recipient's key, and
		// this service holds no coordinator key. Accepting one would mean
		// publishing an artifact whose contents this service never verified.
		return badInput(
			"only a signed kind-%d command may be submitted; wrap-only submission is not supported by this service",
			nip34.KindContextVMIntent)
	}
	digest, err := unsignedMutationDigest(event)
	if err != nil {
		return err
	}
	if digest != claims.EventDigest {
		return badInput("the submitted event is not the command that was prepared")
	}
	recipient, _ := nip34.TagFirst(event, "p")
	if !strings.EqualFold(strings.TrimSpace(recipient), claims.Recipient) {
		return badInput("the submitted command names a different recipient")
	}
	method, _ := nip34.TagFirst(event, "method")
	if strings.TrimSpace(method) != claims.Method {
		return badInput("the submitted command names a different method")
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return badInput("the submitted command does not carry a ContextVM request")
	}
	if strings.TrimSpace(request.Method) != claims.Method {
		return badInput("the submitted ContextVM request names a different method")
	}
	return nil
}

// publishSignedIntent is the only path in this package that reaches a relay.
//
// The guard below is structural rather than defensive: this service must never
// publish a user mutation it authored, so an event that is not already signed by
// somebody else is refused here, before any relay is contacted, no matter which
// caller reached this function.
func publishSignedIntent(ctx context.Context, publisher MutationPublisher, relays []string, event *gonostr.Event) ([]RelayPublicationV1, int, error) {
	switch {
	case event == nil:
		return nil, 0, badInput("a signed event is required")
	case event.ID == gonostr.ZeroID:
		return nil, 0, badInput("the submitted event is unsigned")
	case event.PubKey == (gonostr.PubKey{}):
		return nil, 0, badInput("the submitted event names no signer")
	case event.Sig == [64]byte{}:
		return nil, 0, badInput("the submitted event carries no signature")
	case !event.CheckID():
		return nil, 0, badInput("the submitted event identifier does not match its content")
	case !event.VerifySignature():
		return nil, 0, badInput("the submitted event signature is invalid")
	}
	results, err := publisher.PublishSigned(ctx, relays, event)
	if err != nil {
		return nil, 0, classify(err)
	}
	rendered := make([]RelayPublicationV1, 0, len(results))
	accepted := 0
	for _, result := range results {
		if result.OK {
			accepted++
		}
		rendered = append(rendered, RelayPublicationV1{Relay: result.Relay, OK: result.OK, Error: result.Error})
	}
	if accepted == 0 {
		// Nothing holds the command, so nothing about it is ambiguous: it is a
		// clean failure the caller may retry with the same signed artifact.
		return nil, 0, &Error{
			Code:        CodeUnavailable,
			Message:     "no relay accepted the signed command",
			Remediation: "retry the identical signed event; republishing it is idempotent",
		}
	}
	return rendered, accepted, nil
}

// submittedMutationParams reads the parameters the signed command carries.
//
// They are read from the event rather than taken from the caller alongside it,
// because the event is what will be published: a caller supplying one set of
// parameters for authorization and publishing another would be authorizing a
// command nobody sends.
func submittedMutationParams(event *gonostr.Event, repository string) (map[string]any, error) {
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return nil, badInput("the submitted command does not carry a ContextVM request")
	}
	params := map[string]any{}
	if len(request.Params) != 0 {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return nil, badInput("the submitted command does not carry a parameter object")
		}
	}
	if len(params) > MaxMutationParamKeys {
		return nil, badInput("the submitted command declares more than %d parameters", MaxMutationParamKeys)
	}
	if existing := strings.TrimSpace(fmt.Sprint(params["repo_addr"])); existing != "" && existing != "<nil>" && existing != repository {
		return nil, badInput("the submitted command names a different repository")
	}
	params["repo_addr"] = repository
	return params, nil
}

func contextVMCorrelationID(event *gonostr.Event) (string, error) {
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return "", err
	}
	return strings.Trim(strings.TrimSpace(string(request.ID)), "\""), nil
}

// safeMutationError renders a transport failure without echoing a remote
// payload, a bunker URL, or any ciphertext back to the caller.
func safeMutationError(err error, result cliapp.MutationResult) string {
	kind, code, _, _, _ := cliapp.ErrorMetadata(err)
	if strings.TrimSpace(result.Error) != "" && kind == cliapp.ErrorRejected {
		// An authoritative coordinator rejection is the caller's own answer and
		// is safe to return; everything else is reduced to its classification.
		return result.Error
	}
	return string(kind) + ": " + code
}

func mutationAuthorizationFrom(authorization Authorization) MutationAuthorizationV1 {
	return MutationAuthorizationV1{
		RootPrincipal: authorization.RootPrincipal, DelegatedKey: authorization.DelegatedKey,
		GrantID: authorization.GrantID, Role: authorization.Role,
		PolicyRevision: authorization.PolicyRevision, Generation: authorization.Generation,
	}
}

func signingInstructions() SigningInstructionsV1 {
	return SigningInstructionsV1{
		Scheme: "nip01", Kind: int32(nip34.KindContextVMIntent),
		Notes: []string{
			"Sign the returned unsignedEvent exactly as given: change no tag, no content byte, and no created_at.",
			"Submit the resulting signed event with its preparationToken through submitSignedMutation.",
			"This service never signs a command on your behalf through this flow and never holds your key.",
		},
	}
}

// ---------------------------------------------------------- token encoding

func (k *SecretKeyring) encodePreparation(claims preparationClaims) (string, error) {
	body, err := json.Marshal(claims)
	if err != nil {
		return "", classify(err)
	}
	tag := k.Sign(purposePreparationToken, body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(tag), nil
}

// decodePreparation verifies and decodes a preparation token.
//
// The authentication tag is checked before the payload is interpreted, so a
// forged or edited token is refused without any of its claims ever being
// treated as facts.
func (k *SecretKeyring) decodePreparation(token string, now time.Time) (preparationClaims, error) {
	encodedBody, encodedTag, found := strings.Cut(strings.TrimSpace(token), ".")
	if !found {
		return preparationClaims{}, badInput("the preparation token is malformed")
	}
	body, err := base64.RawURLEncoding.DecodeString(encodedBody)
	if err != nil {
		return preparationClaims{}, badInput("the preparation token is malformed")
	}
	tag, err := base64.RawURLEncoding.DecodeString(encodedTag)
	if err != nil {
		return preparationClaims{}, badInput("the preparation token is malformed")
	}
	if !hmac.Equal(k.Sign(purposePreparationToken, body), tag) {
		return preparationClaims{}, apiError(CodeForbidden, "the preparation token is not authentic")
	}
	var claims preparationClaims
	if err := json.Unmarshal(body, &claims); err != nil {
		return preparationClaims{}, badInput("the preparation token is malformed")
	}
	if claims.Version != preparationTokenVersion {
		return preparationClaims{}, badInput("the preparation token version is not supported by this service")
	}
	if now.UTC().Unix() >= claims.ExpiresAt {
		return preparationClaims{}, &Error{
			Code:        CodeBadUserInput,
			Message:     "the preparation has expired",
			Remediation: "call prepareMutation again and sign the freshly prepared command",
		}
	}
	return claims, nil
}
