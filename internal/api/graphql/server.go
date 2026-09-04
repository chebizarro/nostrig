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
	Authorizer Authorizer
	// Now is injectable so evaluation instants are explicit rather than read
	// implicitly from the wall clock.
	Now func() time.Time
}

// Server is one configured GraphQL endpoint.
type Server struct {
	schema *gql.Schema
	config Config
	deps   Dependencies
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
	return &Server{schema: schema, config: config, deps: deps}, nil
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
	authorizer Authorizer
	cost       *costBudget
	now        time.Time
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
		if httpRequest.Method != http.MethodPost {
			// GET is reserved for the subscription transport and is not a query
			// channel: a query in a URL is a query in a proxy log.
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
		ctx := WithRequestState(httpRequest.Context(), s.deps.Authorizer, s.config.CostBudget, s.deps.Now())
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

// Request is the exported wire shape, so callers and tests can build one
// without restating its field names.
type Request = request
