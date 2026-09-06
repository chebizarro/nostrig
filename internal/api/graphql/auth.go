package graphql

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Authentication modes. They are on the wire in audit context only; a caller
// never selects one by name.
const (
	AuthModeNIP98 = "nip98"
	AuthModeToken = "token"
)

// RequestIdentity is what the transport proved about one caller, and nothing
// more.
//
// It deliberately carries no roles, no scopes, and no repository. Authentication
// establishes which key is asking; what that key may do is resolved separately,
// per field, against current on-Nostr grants. Collapsing the two is how a
// long-lived credential comes to outlive the authority it was issued under.
type RequestIdentity struct {
	Mode string
	// PresentedKey is the key that signed the request. For a derived
	// credential it is empty: no Nostr key signed anything.
	PresentedKey string
	// ExpectedRootPrincipal is set only by a derived credential, which names
	// the principal it may present. Grant resolution must return exactly it.
	ExpectedRootPrincipal string
	// GrantReference pins the exact grant the request claims. It is optional
	// for a signed request and mandatory for a derived credential.
	GrantReference string
	// TokenID names the credential for audit. The secret is never retained.
	TokenID string
	// AuthEventID is the verified authorization event, for audit correlation.
	AuthEventID string
	// Repositories optionally narrows a derived credential further.
	Repositories    []string
	AuthenticatedAt time.Time
}

// signerFor reports the key grant resolution runs against.
//
// A signed request presents its own key, which may be a delegated device key
// the chain certifies. A derived credential presents no key at all, so the
// principal it names is the key resolution starts from -- and the mandatory
// grant reference is what stops that from becoming a standing impersonation:
// the chain must still contain exactly the grant the credential was issued
// against, and revoking it revokes the credential.
func (i RequestIdentity) signerFor() string {
	if strings.TrimSpace(i.PresentedKey) != "" {
		return i.PresentedKey
	}
	return i.ExpectedRootPrincipal
}

// allowsRepository reports whether a credential may address a repository at all.
func (i RequestIdentity) allowsRepository(repository string) bool {
	if len(i.Repositories) == 0 {
		return true
	}
	repository = strings.TrimSpace(repository)
	for _, allowed := range i.Repositories {
		if strings.TrimSpace(allowed) == repository {
			return true
		}
	}
	return false
}

// Authenticator establishes the identity of one HTTP request.
type Authenticator struct {
	NIP98  *NIP98Verifier
	Tokens *TokenRegistry
	Now    func() time.Time
}

// Authenticate resolves exactly one credential from the request.
//
// There is no anonymous path and no fallback between schemes: an endpoint that
// answered when authentication was merely unrecognized would answer whenever an
// attacker could make it unrecognizable.
func (a *Authenticator) Authenticate(request *http.Request, body []byte) (RequestIdentity, error) {
	if a == nil {
		return RequestIdentity{}, apiError(CodeUnauthenticated, "this deployment has no configured authenticator")
	}
	now := time.Now().UTC()
	if a.Now != nil {
		now = a.Now().UTC()
	}
	header := strings.TrimSpace(request.Header.Get("Authorization"))
	if header == "" {
		return RequestIdentity{}, apiError(CodeUnauthenticated, "an Authorization header is required")
	}
	scheme, credential, found := strings.Cut(header, " ")
	if !found {
		return RequestIdentity{}, apiError(CodeUnauthenticated, "the Authorization header is malformed")
	}
	switch {
	case strings.EqualFold(strings.TrimSpace(scheme), AuthorizationScheme):
		verified, err := a.NIP98.Verify(request, body)
		if err != nil {
			return RequestIdentity{}, err
		}
		return RequestIdentity{
			Mode: AuthModeNIP98, PresentedKey: verified.PresentedKey,
			GrantReference: verified.GrantReference, AuthEventID: verified.EventID,
			AuthenticatedAt: now,
		}, nil
	case strings.EqualFold(strings.TrimSpace(scheme), "Bearer"):
		if a.Tokens == nil || a.Tokens.Len() == 0 {
			return RequestIdentity{}, apiError(CodeUnauthenticated, "this deployment provisions no API credentials")
		}
		record, err := a.Tokens.Verify(strings.TrimSpace(credential), now)
		if err != nil {
			return RequestIdentity{}, err
		}
		return RequestIdentity{
			Mode: AuthModeToken, ExpectedRootPrincipal: record.RootPrincipal,
			GrantReference: record.GrantReference, TokenID: record.ID,
			Repositories: append([]string(nil), record.Repositories...), AuthenticatedAt: now,
		}, nil
	default:
		return RequestIdentity{}, apiError(CodeUnauthenticated, "unsupported Authorization scheme")
	}
}

// MethodAuthorizer is the shared taskfabric authorization seam. It is an
// interface so this package depends on the decision rather than on the handler
// that makes it, and so a test can prove the facade's behaviour without a
// team-policy projection behind it.
type MethodAuthorizer interface {
	AuthorizeMethod(context.Context, taskfabric.MethodAuthorizationRequest) (taskfabric.MethodAuthorization, error)
}

// GrantAuthorizer resolves one authenticated identity's authority per field,
// against current on-Nostr grants, through the same seam ContextVM dispatch
// uses.
type GrantAuthorizer struct {
	Identity RequestIdentity
	Methods  MethodAuthorizer
	// Limits bounds how fast one installed app may spend requests. It is
	// consulted only for an installation, and only after authorization has
	// already succeeded: a refusal a caller is not entitled to in the first
	// place must read as forbidden, never as "try again shortly".
	Limits *RateLimiter
	// Observe reports rate-limit consumption to telemetry. It is a one-way
	// callback and is deliberately not consulted: no metric may influence
	// whether a request is admitted.
	Observe func(repository, grantID, outcome string)
	Now     func() time.Time
}

// Authorize answers one field's authorization question.
func (g GrantAuthorizer) Authorize(ctx context.Context, request AuthorizationRequest) (Authorization, error) {
	if g.Methods == nil {
		return Authorization{}, apiError(CodeUnavailable, "this deployment has no configured method authorizer")
	}
	signer := g.Identity.signerFor()
	if strings.TrimSpace(signer) == "" {
		return Authorization{}, apiError(CodeUnauthenticated, "this request carries no verified identity")
	}
	if !g.Identity.allowsRepository(request.Repository) {
		// A credential narrowed to other repositories is refused before any
		// grant is resolved: local narrowing may only remove reach, so there is
		// nothing for resolution to add back.
		return Authorization{}, apiError(CodeForbidden,
			"this credential is not provisioned for the requested repository")
	}
	now := time.Now().UTC()
	if g.Now != nil {
		now = g.Now().UTC()
	}
	// Every request re-resolves. The grant is never cached across requests and
	// never carried forward from authentication: a credential presented one
	// second after its grant was revoked must be refused, and the only way to
	// guarantee that is to ask again.
	decision, err := g.Methods.AuthorizeMethod(ctx, taskfabric.MethodAuthorizationRequest{
		Signer:                signer,
		ExpectedRootPrincipal: g.Identity.ExpectedRootPrincipal,
		Repository:            request.Repository,
		Method:                request.Method,
		Params:                request.Params,
		GrantReference:        g.Identity.GrantReference,
		CommandAt:             now,
		RequireRepositoryWide: request.RequireRepositoryWide,
	})
	if err != nil {
		return Authorization{}, classifyAuthorization(err)
	}
	if decision.AppInstallation != nil {
		repository := strings.TrimSpace(request.Repository)
		limitErr := g.Limits.Allow(InstallationKey{Repository: repository, GrantID: decision.GrantID})
		if g.Observe != nil {
			// Both outcomes are reported, not only the refusals: a rate-limit
			// rate is only readable against the requests it happened among.
			outcome := "ok"
			if limitErr != nil {
				outcome = "refused"
			}
			g.Observe(repository, decision.GrantID, outcome)
		}
		if limitErr != nil {
			return Authorization{}, limitErr
		}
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

// classifyAuthorization keeps the two authorization outcomes distinguishable.
//
// "The evidence says no" and "the evidence does not support a decision" are
// different answers, and collapsing them is how an incomplete projection comes
// to read as a denial -- or, far worse, how a retry policy written for one
// silently papers over the other.
func classifyAuthorization(err error) error {
	var decision *taskfabric.AuthorizationError
	if errors.As(err, &decision) {
		if decision.Unresolved {
			return &Error{
				Code:        CodeIncompleteAuthorization,
				Message:     "authorization evidence is incomplete for this request: " + decision.Reason,
				Remediation: "retry once the repository's team-policy projection is complete",
			}
		}
		return &Error{
			Code:    CodeForbidden,
			Message: "current grants do not admit this request: " + decision.Reason,
		}
	}
	return classify(err)
}
