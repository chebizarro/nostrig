package graphql

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	gql "github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

//go:embed schema.graphql
var schemaSource string

// SchemaSource returns the published v1 schema document. It is the contract, so
// it is exported: a client generator and this server must read the same bytes.
func SchemaSource() string { return schemaSource }

// AuthorizationRequest is one per-field authorization question.
type AuthorizationRequest struct {
	// Method is the canonical registry method the field calls. Authorizing a
	// field against anything else -- an HTTP route, a GraphQL field name -- would
	// let the scope a grant names drift from the capability it admits.
	Method     string
	Repository string
	Params     map[string]any
	// RequireRepositoryWide marks a query about the repository as a whole. A
	// grant narrowed to one team or project must not satisfy it.
	RequireRepositoryWide bool
}

// Authorization is the resolved authority for one field.
//
// RootPrincipal is the canonical identity every visibility rule decides
// against. The presented key may be a delegated one; it is retained for audit
// and never substituted for the root.
type Authorization struct {
	PresentedKey   string
	RootPrincipal  string
	DelegatedKey   string
	GrantID        string
	ChainDigest    string
	PolicyRevision string
	Generation     string
	Team           string
	Project        string
	ProjectScopes  []string
	TaskScopes     []string
	// Role is the single service role the method descriptor was satisfied by.
	Role string
}

// Authorizer resolves the authenticated caller's authority for one method.
//
// It is an interface because authentication is a separate concern from reading:
// this package must be able to prove its visibility and evidence behaviour
// without a signing identity in the test, and the strict NIP-98 and
// grant-referencing token verifiers land behind exactly this seam.
type Authorizer interface {
	Authorize(context.Context, AuthorizationRequest) (Authorization, error)
}

// AuthorizerFunc adapts a function to Authorizer.
type AuthorizerFunc func(context.Context, AuthorizationRequest) (Authorization, error)

func (f AuthorizerFunc) Authorize(ctx context.Context, request AuthorizationRequest) (Authorization, error) {
	return f(ctx, request)
}

// DenyAllAuthorizer is the default. An unconfigured server answers nothing,
// because the failure mode of the opposite default is a public index.
type DenyAllAuthorizer struct{}

func (DenyAllAuthorizer) Authorize(context.Context, AuthorizationRequest) (Authorization, error) {
	return Authorization{}, apiError(CodeUnauthenticated, "this deployment has no configured authorizer")
}

// ProjectedReads is the landed read gateway this facade delegates to.
type ProjectedReads interface {
	Execute(context.Context, taskfabric.ProjectedReadRequest) (any, error)
}

// Dependencies are the process-external seams of one API server.
type Dependencies struct {
	// Store is the read-only index the consistency guard observes. It is used
	// for generation evidence only; every row is read by a landed service.
	Store indexstore.Store
	// Reads is the projected read gateway.
	Reads ProjectedReads
	// Authorizer resolves per-field authority. A nil authorizer denies.
	//
	// It is set per request by the transport once the caller is authenticated;
	// a value left here is the fallback an unauthenticated path would use, and
	// its default denies.
	Authorizer Authorizer
	// Authenticator establishes who is asking. A nil authenticator refuses
	// every request, which is the correct posture for an endpoint with no
	// verifier attached.
	Authenticator *Authenticator
	// MethodAuthorizer is the shared taskfabric seam. It is held directly as
	// well as behind Authorizer because the delegated-signing flow must
	// independently resolve the broker's own key.
	MethodAuthorizer MethodAuthorizer
	// Mutations are the seams of the publishable surface.
	Mutations MutationDependencies
	// Secrets is the process keyring. Every local secret this service needs is
	// derived from it with a purpose label, so a subscription cursor and a
	// preparation token can never be forged from one another.
	Secrets *SecretKeyring
	// Subscriptions bounds the generation stream.
	Subscriptions SubscriptionConfig
	// InstallationLimits bounds how fast one installed third-party app may
	// spend requests. A nil limiter does not limit, which is the correct
	// posture for a deployment that has not configured one: a rate limit is
	// capacity management, and refusing everything because none was configured
	// would be an outage rather than a protection.
	InstallationLimits *RateLimiter
	// ObserveInstallationLimit reports rate-limit consumption to telemetry. It
	// is one-way: nothing here reads a metric back, and no counter influences
	// whether a request is admitted.
	ObserveInstallationLimit func(repository, grantID, outcome string)
	// Now is injectable so evaluation instants are explicit rather than read
	// implicitly from the wall clock.
	Now func() time.Time
}

// Server is one configured GraphQL endpoint.
type Server struct {
	schema  *gql.Schema
	config  Config
	deps    Dependencies
	streams *streamLimiter
}

// NewServer validates the configuration and compiles the schema against the
// resolver. A schema that does not match its resolver is a startup failure, not
// a runtime surprise.
func NewServer(deps Dependencies, config Config) (*Server, error) {
	config = config.withDefaults()
	if err := config.validate(); err != nil {
		return nil, err
	}
	if deps.Authorizer == nil {
		deps.Authorizer = DenyAllAuthorizer{}
	}
	if deps.Now == nil {
		deps.Now = func() time.Time { return time.Now().UTC() }
	}
	if deps.Mutations.Secrets == nil {
		deps.Mutations.Secrets = deps.Secrets
	}
	if deps.Secrets == nil {
		deps.Secrets = deps.Mutations.Secrets
	}
	deps.Subscriptions = deps.Subscriptions.withDefaults()
	if err := deps.Mutations.validate(); err != nil {
		return nil, err
	}
	resolver := &queryResolver{deps: deps, guard: ReadConsistencyGuard{Store: deps.Store}}
	options := []gql.SchemaOpt{
		gql.UseFieldResolvers(),
		gql.UseStringDescriptions(),
		gql.MaxDepth(config.MaxDepth),
		gql.MaxParallelism(config.MaxParallelism),
		gql.MaxQueryLength(config.MaxDocumentBytes),
	}
	if config.DisableIntrospection {
		options = append(options, gql.DisableIntrospection())
	}
	schema, err := gql.ParseSchema(schemaSource, resolver, options...)
	if err != nil {
		return nil, fmt.Errorf("compile collaboration API schema: %w", err)
	}
	return &Server{schema: schema, config: config, deps: deps, streams: newStreamLimiter(deps.Subscriptions.MaxStreams)}, nil
}

// Schema exposes the compiled schema for tests and readiness checks.
func (s *Server) Schema() *gql.Schema { return s.schema }

// Config reports the effective, validated configuration.
func (s *Server) Config() Config { return s.config }

// request is the wire shape of one GraphQL HTTP request.
type request struct {
	Query         string                 `json:"query"`
	OperationName string                 `json:"operationName"`
	Variables     map[string]interface{} `json:"variables"`
}

// requestState is the per-request authority and budget. It lives in the context
// rather than on the resolver so two concurrent requests cannot observe each
// other's identity or spend each other's budget.
type requestState struct {
	// authorizer is bound to the identity this request authenticated as. It
	// lives here rather than on the server because two concurrent requests are
	// two different callers with two different authorities.
	authorizer Authorizer
	cost       *costBudget
	now        time.Time
	// probe marks the counting pass. During it every resolver records the root
	// field it was reached through and returns immediately: nothing is read,
	// nothing is authorized, and nothing is published.
	probe bool
	mu    sync.Mutex
	roots []string
	// mutationRoots counts the root fields of the publishable surface the
	// document would execute.
	mutationRoots int
}

// errProbeOnly ends a resolver during the counting pass. Its message never
// reaches a caller: the probe's whole response is discarded.
var errProbeOnly = apiError(CodeInternal, "counting pass")

// recordRoot notes one root field the document reaches.
func (s *requestState) recordRoot(field string, mutation bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roots = append(s.roots, field)
	if mutation {
		s.mutationRoots++
	}
}

// probing reports whether this is the counting pass, recording the root as it
// answers so a caller only has to ask once.
func (s *requestState) probing(field string, mutation bool) bool {
	if s == nil || !s.probe {
		return false
	}
	s.recordRoot(field, mutation)
	return true
}

type requestStateKey struct{}

// WithRequestState installs one request's authority and budget. It is exported
// so the authentication layer can build the state it verified.
func WithRequestState(ctx context.Context, authorizer Authorizer, budget int, now time.Time) context.Context {
	if authorizer == nil {
		authorizer = DenyAllAuthorizer{}
	}
	if budget <= 0 {
		budget = DefaultCostBudget
	}
	return context.WithValue(ctx, requestStateKey{}, &requestState{
		authorizer: authorizer, cost: newCostBudget(budget), now: now.UTC(),
	})
}

// withProbeState installs the counting pass.
func withProbeState(ctx context.Context, now time.Time) (context.Context, *requestState) {
	state := &requestState{
		authorizer: DenyAllAuthorizer{}, cost: newCostBudget(DefaultCostBudget),
		now: now.UTC(), probe: true,
	}
	return context.WithValue(ctx, requestStateKey{}, state), state
}

func requestFrom(ctx context.Context) (*requestState, error) {
	state, ok := ctx.Value(requestStateKey{}).(*requestState)
	if !ok || state == nil {
		// Reaching a resolver without request state means the transport did not
		// establish who is asking. Answering anyway would be an unauthenticated
		// read, so this fails closed.
		return nil, apiError(CodeUnauthenticated, "this request carries no verified identity")
	}
	return state, nil
}

// Exec runs one already-authenticated operation. The HTTP handler is a thin
// wrapper over it, so a future transport does not have to reimplement the
// bounds or the error rendering.
func (s *Server) Exec(ctx context.Context, req request) *gql.Response {
	if len(req.Query) > s.config.MaxDocumentBytes {
		return errorResponse(apiError(CodeBadUserInput, fmt.Sprintf(
			"GraphQL document of %d bytes exceeds the %d byte maximum", len(req.Query), s.config.MaxDocumentBytes)))
	}
	if strings.TrimSpace(req.Query) == "" {
		return errorResponse(apiError(CodeBadUserInput, "a GraphQL document is required"))
	}
	// The counting pass runs first and reaches no store, no authorizer, and no
	// relay. It exists so a document that would apply two mutations is refused
	// before the first one is applied: refusing the second field mid-execution
	// would leave the caller holding a half-applied pair, which is exactly the
	// outcome the one-root-mutation rule exists to prevent.
	probeCtx, probe := withProbeState(ctx, s.deps.Now())
	s.schema.Exec(probeCtx, req.Query, req.OperationName, req.Variables)
	if probe.mutationRoots > 1 {
		return errorResponse(&Error{
			Code:        CodeBadUserInput,
			Message:     "a mutation operation may contain exactly one root field",
			Remediation: "send each mutation as its own request",
		})
	}
	return s.schema.Exec(ctx, req.Query, req.OperationName, req.Variables)
}

// Handler serves the endpoint over HTTP.
//
// Authentication is not performed here in this revision: the handler installs
// the configured authorizer and every root field is authorized against it. A
// deployment whose authorizer is the default therefore answers nothing, which is
// the correct behaviour for an endpoint with no verifier attached yet.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, httpRequest *http.Request) {
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		if httpRequest.Method == http.MethodGet {
			// GET is the subscription transport and is not a query channel: a
			// query in a URL is a query in a proxy log, so only the
			// event-stream negotiation is served here.
			if !strings.Contains(httpRequest.Header.Get("Accept"), "text/event-stream") {
				writeResponse(writer, http.StatusMethodNotAllowed, errorResponse(apiError(CodeBadUserInput,
					"the GraphQL endpoint accepts POST for queries and GET only with Accept: text/event-stream")))
				return
			}
			identity, err := s.deps.Authenticator.Authenticate(httpRequest, nil)
			if err != nil {
				writeResponse(writer, http.StatusUnauthorized, errorResponse(classifyToAPIError(err)))
				return
			}
			s.serveEventStream(writer, httpRequest, identity)
			return
		}
		if httpRequest.Method != http.MethodPost {
			writeResponse(writer, http.StatusMethodNotAllowed,
				errorResponse(apiError(CodeBadUserInput, "the GraphQL endpoint accepts POST")))
			return
		}
		if contentType := httpRequest.Header.Get("Content-Type"); contentType != "" {
			if media := strings.TrimSpace(strings.Split(contentType, ";")[0]); media != "application/json" {
				writeResponse(writer, http.StatusUnsupportedMediaType,
					errorResponse(apiError(CodeBadUserInput, "the GraphQL endpoint accepts application/json")))
				return
			}
		}
		body := http.MaxBytesReader(writer, httpRequest.Body, s.config.MaxBodyBytes)
		raw, err := io.ReadAll(body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeResponse(writer, http.StatusRequestEntityTooLarge, errorResponse(apiError(
					CodeBadUserInput, fmt.Sprintf("request body exceeds the %d byte maximum", s.config.MaxBodyBytes))))
				return
			}
			writeResponse(writer, http.StatusBadRequest,
				errorResponse(apiError(CodeBadUserInput, "request body could not be read")))
			return
		}
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, "[") {
			// Batching would let one authenticated request carry several
			// operations whose costs and identities are hard to attribute
			// individually. One request, one operation.
			writeResponse(writer, http.StatusBadRequest,
				errorResponse(apiError(CodeBadUserInput, "batched GraphQL requests are not accepted")))
			return
		}
		var parsed request
		decoder := json.NewDecoder(strings.NewReader(trimmed))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&parsed); err != nil {
			writeResponse(writer, http.StatusBadRequest,
				errorResponse(apiError(CodeBadUserInput, "request body is not a GraphQL request object")))
			return
		}
		identity, err := s.deps.Authenticator.Authenticate(httpRequest, raw)
		if err != nil {
			// Authentication failures are answered before the document is even
			// parsed for meaning, so an unauthenticated caller learns nothing
			// about the schema beyond what the published contract already says.
			writeResponse(writer, http.StatusUnauthorized, errorResponse(classifyToAPIError(err)))
			return
		}
		authorizer := s.authorizerFor(identity)
		ctx := WithRequestState(httpRequest.Context(), authorizer, s.config.CostBudget, s.deps.Now())
		writeResponse(writer, http.StatusOK, s.Exec(ctx, parsed))
	})
}

func errorResponse(err *Error) *gql.Response {
	return &gql.Response{Errors: []*gqlerrors.QueryError{{
		Message: err.Message, Err: err, ResolverError: err, Extensions: err.Extensions(),
	}}}
}

func writeResponse(writer http.ResponseWriter, status int, response *gql.Response) {
	body, err := json.Marshal(response)
	if err != nil {
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}
	writer.WriteHeader(status)
	_, _ = writer.Write(body)
}

// authorizerFor binds one authenticated identity to the shared grant seam.
//
// A new authorizer is built per request rather than shared, so one caller's
// resolved authority can never be observed -- or reused -- by another.
func (s *Server) authorizerFor(identity RequestIdentity) Authorizer {
	if s.deps.MethodAuthorizer != nil {
		return GrantAuthorizer{
			Identity: identity, Methods: s.deps.MethodAuthorizer,
			Limits: s.deps.InstallationLimits, Observe: s.deps.ObserveInstallationLimit,
			Now: s.deps.Now,
		}
	}
	// A deployment with no method authorizer answers nothing. The fallback is
	// the configured Authorizer, whose default denies: the failure mode of the
	// opposite default is a public index.
	if s.deps.Authorizer != nil {
		return s.deps.Authorizer
	}
	return DenyAllAuthorizer{}
}

// validate refuses a half-configured mutation surface at startup.
//
// A deployment that could prepare a command but not verify its submission, or
// that named relays but no coordinator, would fail at the moment a caller
// depends on it. Refusing here makes the misconfiguration an operator's problem
// before it is a caller's.
func (d MutationDependencies) validate() error {
	// The keyring is deliberately not a signal here: it is the process-wide
	// secret every local artifact is derived from, and a read-only deployment
	// that serves subscriptions needs one without publishing anything.
	configured := strings.TrimSpace(d.Recipient) != "" || d.Publisher != nil ||
		d.Delegated != nil || d.Broker.Len() != 0 || len(d.Relays) != 0
	if !configured {
		return nil
	}
	switch {
	case strings.TrimSpace(d.Recipient) == "":
		return fmt.Errorf("the mutation surface requires a coordinator recipient")
	case d.Secrets == nil:
		return fmt.Errorf("the mutation surface requires a preparation secret")
	case len(d.Relays) == 0:
		return fmt.Errorf("the mutation surface requires at least one relay")
	case d.Publisher == nil:
		return fmt.Errorf("the mutation surface requires a signed-event publisher")
	case d.Broker.Len() != 0 && d.Delegated == nil:
		return fmt.Errorf("a configured delegated signer requires a mutation transport")
	}
	return nil
}

// classifyToAPIError narrows any error to the stable vocabulary for transport
// rendering.
func classifyToAPIError(err error) *Error {
	if classified := classify(err); classified != nil {
		return classified
	}
	return apiError(CodeInternal, "unclassified failure")
}

// Request is the exported wire shape, so callers and tests can build one
// without restating its field names.
type Request = request
