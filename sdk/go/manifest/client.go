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
		return &RateLimitError{APIError: api, RetryAfter: parseRetryAfterSeconds(first.Message)}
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
		Query: `query Tasks($repository:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  tasks(repository:$repository,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    tasks{ id title status }
    evidence{ generationId complete }
  }
}`,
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
		Query: `query Task($repository:String!,$task:String!,$allowIncomplete:Boolean){
  task(repository:$repository,task:$task,allowIncomplete:$allowIncomplete){
    found
    task{ id title status }
    evidence{ generationId complete }
  }
}`,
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
		Query: `query Search($repository:String!,$text:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  search(repository:$repository,text:$text,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    results{ id title }
    evidence{ generationId complete }
  }
}`,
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
		Query: `query Comments($repository:String!,$task:String!,$limit:Int,$allowIncomplete:Boolean){
  comments(repository:$repository,task:$task,limit:$limit,allowIncomplete:$allowIncomplete){
    comments{ id body author }
    evidence{ generationId complete }
  }
}`,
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
		Query: `query Projects($repository:String!,$limit:Int,$allowIncomplete:Boolean){
  projects(repository:$repository,limit:$limit,allowIncomplete:$allowIncomplete){
    projects{ id name }
    evidence{ generationId complete }
  }
}`,
		Variables: map[string]any{
			"repository": input.Repository, "limit": defaultLimit(input.Limit),
			"allowIncomplete": input.AllowIncomplete,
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
		Method: method,
		Query: `mutation Prepare($repository:String!,$method:String!,$params:JSON!){
  prepareMutation(repository:$repository,method:$method,params:$params){
    preparationToken
    unsignedEvent
    method
    expiresAt
  }
}`,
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
		Query: `mutation Submit($repository:String!,$preparationToken:String!,$signedEvent:JSON!){
  submitSignedMutation(repository:$repository,preparationToken:$preparationToken,signedEvent:$signedEvent){
    accepted
    eventId
  }
}`,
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
