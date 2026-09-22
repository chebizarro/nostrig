package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultMaxResponseBytes bounds a response this client will read. A server
// that answered without bound could exhaust a client that trusted it.
const DefaultMaxResponseBytes int64 = 8 << 20

// Config configures one client.
type Config struct {
	// Endpoint is the absolute URL of the GraphQL endpoint, for example
	// https://api.example/graphql. It is used verbatim, both as the request
	// target and as the URL the authorization event commits to, so the two can
	// never disagree.
	Endpoint string
	// Credential presents the installation this client acts under.
	Credential Credential
	// HTTPClient is optional. Supplying one is how a caller sets timeouts,
	// proxies, and transport limits; this package sets none of those for you.
	HTTPClient *http.Client
	// MaxResponseBytes bounds a response body. Zero uses the default.
	MaxResponseBytes int64
	// Now is injectable so a test can pin the instant an authorization event
	// commits to.
	Now func() time.Time
}

// Client is a thin, typed client for the frozen v1 contract.
//
// It is thin on purpose. Everything it knows about the wire is generated from
// the published contract, and everything it does is one HTTP round trip that a
// caller could have made by hand. It adds three things worth having: the
// authorization header, the fast-fail scope check, and typed errors.
type Client struct {
	endpoint   string
	credential Credential
	http       *http.Client
	maxBytes   int64
	now        func() time.Time
}

// New builds a client, refusing a configuration that cannot produce a valid
// request.
func New(config Config) (*Client, error) {
	endpoint := strings.TrimSpace(config.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("an endpoint is required")
	}
	if err := config.Credential.Validate(); err != nil {
		return nil, err
	}
	client := config.HTTPClient
	if client == nil {
		// A default with no timeout would hang forever on a stalled server.
		client = &http.Client{Timeout: 30 * time.Second}
	}
	maxBytes := config.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResponseBytes
	}
	now := config.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Client{endpoint: endpoint, credential: config.Credential, http: client, maxBytes: maxBytes, now: now}, nil
}

// ContractSchemaIdentity reports the published contract this client was
// generated against, so a mismatch with a deployment is visible.
func (c *Client) ContractSchemaIdentity() string { return ContractSchemaID }

// Installation reports the scope this client validates against locally.
func (c *Client) Installation() Installation { return c.credential.Installation }

// Request is one GraphQL operation.
type Request struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
	// Method is the canonical registry method this document exercises. It is
	// required, and it is the caller's declaration rather than something this
	// package infers from the document: parsing GraphQL to guess a method would
	// be a second, weaker copy of the server's own field-to-method map.
	//
	// Typed helpers below fill it in, so a caller using them cannot get it
	// wrong; a caller writing a raw document is stating what it believes it is
	// calling, and the fast-fail check holds it to that.
	Method string `json:"-"`
}

// Response is one GraphQL result.
type Response struct {
	Data   json.RawMessage `json:"data"`
	Errors []responseError `json:"errors,omitempty"`
}

type responseError struct {
	Message    string         `json:"message"`
	Path       []any          `json:"path,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

// Do runs one request: fast-fail scope check, sign, send, classify.
//
// The order matters. The scope check runs FIRST, before a signature is produced
// and before a byte is sent, because a call the installation cannot make is a
// call that should cost nothing.
func (c *Client) Do(ctx context.Context, request Request) (*Response, error) {
	if strings.TrimSpace(request.Method) == "" {
		return nil, fmt.Errorf("a request must declare the registry method it exercises")
	}
	if err := c.credential.Installation.CheckMethod(request.Method); err != nil {
		return nil, err
	}
	body, err := json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{Query: request.Query, Variables: request.Variables})
	if err != nil {
		return nil, err
	}
	header, err := c.credential.AuthorizationHeader(ctx, http.MethodPost, c.endpoint, body, c.now())
	if err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Authorization", header)

	httpResponse, err := c.http.Do(httpRequest)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(httpResponse.Body, 1<<16))
		_ = httpResponse.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(httpResponse.Body, c.maxBytes))
	if err != nil {
		return nil, err
	}
	var response Response
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("decode response (HTTP %d): %w", httpResponse.StatusCode, err)
	}
	if err := classify(response.Errors); err != nil {
		return nil, err
	}
	if httpResponse.StatusCode >= 400 && len(response.Errors) == 0 {
		return nil, &APIError{Code: CodeInternal,
			Message: fmt.Sprintf("the service returned HTTP %d with no classified error", httpResponse.StatusCode)}
	}
	return &response, nil
}

// classify turns the first GraphQL error into a typed Go error.
//
// The first is used rather than a joined summary because the codes are what a
// caller branches on, and a joined error has no single code. Every error is
// still available on the response for a caller that wants them all.
func classify(errors []responseError) error {
	if len(errors) == 0 {
		return nil
	}
	first := errors[0]
	code, _ := first.Extensions["code"].(string)
	remediation, _ := first.Extensions["remediation"].(string)
	path := make([]string, 0, len(first.Path))
	for _, element := range first.Path {
		path = append(path, fmt.Sprint(element))
	}
	api := APIError{Code: code, Message: first.Message, Remediation: remediation, Path: path}
	if code == CodeRateLimited {
		// The backoff travels structurally in the extensions, like the code
		// itself, rather than being parsed out of the human message.
		var retryAfter time.Duration
		if seconds, ok := first.Extensions["retry_after_seconds"].(float64); ok && seconds > 0 {
			retryAfter = time.Duration(seconds) * time.Second
		} else {
			// Compatibility fallback for a server that predates the extension
			// and carries the hint only in the prose message. Temporary; see
			// parseRetryAfterSeconds for the removal trigger (nostrig-idfs).
			retryAfter = parseRetryAfterSeconds(first.Message)
		}
		return &RateLimitError{APIError: api, RetryAfter: retryAfter}
	}
	return &api
}

// --- Typed read helpers -----------------------------------------------------
//
// One helper per GraphQL field the v1 profiles can reach. Each names its own
// registry method, so a caller cannot address a capability it did not intend.
// Documents are written out rather than assembled, because a query builder is a
// second grammar to get wrong and the published SDL is already the contract.

// TasksInput bounds one task listing.
type TasksInput struct {
	Repository      string
	Limit           int32
	Cursor          string
	AllowIncomplete bool
}

// Tasks lists tasks. Method: task/list.
func (c *Client) Tasks(ctx context.Context, input TasksInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodTaskList,
		Query:  Documents()[MethodTaskList],
		Variables: map[string]any{
			"repository": input.Repository, "limit": defaultLimit(input.Limit),
			"cursor": input.Cursor, "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// TaskInput names one task.
type TaskInput struct {
	Repository      string
	Task            string
	AllowIncomplete bool
}

// Task reads one task. Method: task/get.
func (c *Client) Task(ctx context.Context, input TaskInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodTaskGet,
		Query:  Documents()[MethodTaskGet],
		Variables: map[string]any{
			"repository": input.Repository, "task": input.Task, "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// SearchInput bounds one search.
type SearchInput struct {
	Repository      string
	Text            string
	Limit           int32
	Cursor          string
	AllowIncomplete bool
}

// Search runs a full-text search. Method: task/search.
func (c *Client) Search(ctx context.Context, input SearchInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodTaskSearch,
		Query:  Documents()[MethodTaskSearch],
		Variables: map[string]any{
			"repository": input.Repository, "text": input.Text, "limit": defaultLimit(input.Limit),
			"cursor": input.Cursor, "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// CommentsInput names one task's comment page.
type CommentsInput struct {
	Repository      string
	Task            string
	Limit           int32
	AllowIncomplete bool
}

// Comments reads one task's comments. Method: task/get -- reading a task's
// comments is reading the task, and the contract says so.
func (c *Client) Comments(ctx context.Context, input CommentsInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodTaskGet,
		Query:  documentCommentsRead,
		Variables: map[string]any{
			"repository": input.Repository, "task": input.Task,
			"limit": defaultLimit(input.Limit), "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// ProjectsInput bounds one project listing.
type ProjectsInput struct {
	Repository      string
	Limit           int32
	AllowIncomplete bool
}

// Projects lists projects. Method: project/list.
func (c *Client) Projects(ctx context.Context, input ProjectsInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodProjectList,
		Query:  Documents()[MethodProjectList],
		Variables: map[string]any{
			"repository": input.Repository, "limit": defaultLimit(input.Limit),
			"allowIncomplete": input.AllowIncomplete,
		},
	})
}

// InitiativesInput bounds one initiative listing.
type InitiativesInput struct {
	Repository      string
	Team            string
	Limit           int32
	AllowIncomplete bool
}

// Initiatives lists initiatives. Method: initiative/list.
func (c *Client) Initiatives(ctx context.Context, input InitiativesInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodInitiativeList,
		Query:  Documents()[MethodInitiativeList],
		Variables: map[string]any{
			"repository": input.Repository, "team": input.Team,
			"limit": defaultLimit(input.Limit), "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// ProjectHealthInput names one project's health stream.
type ProjectHealthInput struct {
	Repository      string
	Project         string
	Limit           int32
	AllowIncomplete bool
}

// ProjectHealth lists one project's retained health updates. Method:
// project/health-list.
func (c *Client) ProjectHealth(ctx context.Context, input ProjectHealthInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodProjectHealthList,
		Query:  Documents()[MethodProjectHealthList],
		Variables: map[string]any{
			"repository": input.Repository, "project": input.Project,
			"limit": defaultLimit(input.Limit), "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// ProjectRollupInput names one project to roll up.
type ProjectRollupInput struct {
	Repository      string
	Project         string
	AllowIncomplete bool
}

// ProjectRollup computes one project's progress. Method: project/rollup.
func (c *Client) ProjectRollup(ctx context.Context, input ProjectRollupInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodProjectRollup,
		Query:  Documents()[MethodProjectRollup],
		Variables: map[string]any{
			"repository": input.Repository, "project": input.Project,
			"allowIncomplete": input.AllowIncomplete,
		},
	})
}

// RoadmapInput bounds one roadmap listing.
//
// Team is worth setting. An unscoped roadmap asks about the repository as a
// whole, so the coordinator requires repository-wide authority for it; a team
// grant answers a team-scoped one.
type RoadmapInput struct {
	Repository      string
	Team            string
	IncludeRollup   bool
	Limit           int32
	AllowIncomplete bool
}

// Roadmap lists a repository's projects in roadmap order. Method: roadmap/list.
func (c *Client) Roadmap(ctx context.Context, input RoadmapInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodRoadmapList,
		Query:  Documents()[MethodRoadmapList],
		Variables: map[string]any{
			"repository": input.Repository, "team": input.Team,
			"includeRollup": input.IncludeRollup, "limit": defaultLimit(input.Limit),
			"allowIncomplete": input.AllowIncomplete,
		},
	})
}

// InboxInput bounds one page of the authenticated principal's inbox.
//
// There is deliberately no Owner field. The owner is the principal this client
// authenticates as, resolved by the coordinator from the grant chain; a field
// here could only name the same principal or be refused, and offering it would
// suggest otherwise.
type InboxInput struct {
	Repository      string
	AfterCursor     string
	IncludeRead     bool
	Limit           int32
	AllowIncomplete bool
}

// Inbox lists the authenticated principal's notifications. Method: inbox/list.
func (c *Client) Inbox(ctx context.Context, input InboxInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodInboxList,
		Query:  Documents()[MethodInboxList],
		Variables: map[string]any{
			"repository": input.Repository, "afterCursor": input.AfterCursor,
			"includeRead": input.IncludeRead, "limit": defaultLimit(input.Limit),
			"allowIncomplete": input.AllowIncomplete,
		},
	})
}

// NotificationPreferencesInput names the repository whose preferences govern.
type NotificationPreferencesInput struct {
	Repository      string
	AllowIncomplete bool
}

// NotificationPreferences reads the preference document governing the
// authenticated principal. Method: notify-prefs/get.
func (c *Client) NotificationPreferences(ctx context.Context, input NotificationPreferencesInput) (*Response, error) {
	return c.Do(ctx, Request{
		Method: MethodNotifyPrefsGet,
		Query:  Documents()[MethodNotifyPrefsGet],
		Variables: map[string]any{
			"repository": input.Repository, "allowIncomplete": input.AllowIncomplete,
		},
	})
}

// --- Mutation flow ----------------------------------------------------------
//
// Writes are two steps, and that shape is the whole point: PrepareMutation
// returns an UNSIGNED event, the caller signs it with a key this package never
// sees, and SubmitSignedMutation forwards those exact bytes. There is no
// one-call write, because a one-call write would mean something other than the
// caller authored the change.

// PreparedMutation is an unsigned command awaiting the caller's signature.
type PreparedMutation struct {
	PreparationToken string          `json:"preparationToken"`
	UnsignedEvent    json.RawMessage `json:"unsignedEvent"`
	Method           string          `json:"method"`
	ExpiresAt        int64           `json:"expiresAt"`
}

// PrepareMutation asks the coordinator for the unsigned event one write needs.
//
// The method is validated against the installation first, so a write outside
// the installed profiles never reaches the wire.
func (c *Client) PrepareMutation(ctx context.Context, repository, method string, params map[string]any) (*Response, error) {
	return c.Do(ctx, Request{
		Method:    method,
		Query:     DocumentPrepareMutation,
		Variables: map[string]any{"repository": repository, "method": method, "params": params},
	})
}

// SubmitSignedMutation forwards the caller's signed bytes unchanged.
//
// It declares the same method the preparation did, so the fast-fail check binds
// the whole two-step flow rather than only its first half.
func (c *Client) SubmitSignedMutation(ctx context.Context, repository, method, preparationToken string, signedEvent json.RawMessage) (*Response, error) {
	return c.Do(ctx, Request{
		Method: method,
		Query:  DocumentSubmitSignedMutation,
		Variables: map[string]any{
			"repository": repository, "preparationToken": preparationToken,
			"signedEvent": json.RawMessage(signedEvent),
		},
	})
}

func defaultLimit(limit int32) int32 {
	if limit <= 0 {
		return 25
	}
	return limit
}
