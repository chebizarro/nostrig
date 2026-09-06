// Package gitlab implements the read-only GitLab REST boundary used by
// development automation observation sources.
package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPageLimit    = 50
	MaximumPageLimit    = 100
	maximumReadAttempts = 4
	maximumRetryDelay   = 30 * time.Second
	maximumCursorLength = 4096
)

type ErrorClass string

const (
	ErrorBlockedConfiguration ErrorClass = "blocked_configuration"
	ErrorRateLimit            ErrorClass = "rate_limit"
	ErrorBinding              ErrorClass = "binding_failure"
	ErrorTransient            ErrorClass = "transient"
	ErrorResponse             ErrorClass = "response_failure"
)

type HTTPError struct {
	StatusCode int
	Class      ErrorClass
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("GitLab read failed (%d): %s", e.StatusCode, e.Class)
}
func ErrorClassOf(err error) ErrorClass {
	var value *HTTPError
	if errors.As(err, &value) {
		return value.Class
	}
	return ""
}

type RepositoryKey struct{ Project string }
type PageOptions struct {
	Cursor string
	Limit  int
	ETag   string
}
type PageInfo struct {
	ETag        string
	NotModified bool
	NextCursor  string
}

type MergeRequest struct {
	IID            int64      `json:"iid"`
	Title          string     `json:"title"`
	Description    string     `json:"description"`
	State          string     `json:"state"`
	TargetBranch   string     `json:"target_branch"`
	SourceBranch   string     `json:"source_branch"`
	MergedAt       *time.Time `json:"merged_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	WebURL         string     `json:"web_url"`
}
type MergeRequestPage struct {
	MergeRequests []MergeRequest
	PageInfo
}

type IssueMilestone struct {
	IID         int64  `json:"iid"`
	Title       string `json:"title"`
	Description string `json:"description"`
	State       string `json:"state"`
	DueDate     string `json:"due_date"`
}
type IssueUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}
type Issue struct {
	IID         int64           `json:"iid"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	State       string          `json:"state"`
	Labels      []string        `json:"labels"`
	Milestone   *IssueMilestone `json:"milestone"`
	Assignee    *IssueUser      `json:"assignee"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	WebURL      string          `json:"web_url"`
}
type IssuePage struct {
	Issues []Issue
	PageInfo
}
type IssueNote struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	Author    IssueUser `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	System    bool      `json:"system"`
}
type IssueNotePage struct {
	Notes []IssueNote
	PageInfo
}

type Commit struct {
	ID            string    `json:"id"`
	Message       string    `json:"message"`
	AuthoredDate  time.Time `json:"authored_date"`
	CommittedDate time.Time `json:"committed_date"`
	CreatedAt     time.Time `json:"created_at"`
}
type CommitPage struct {
	Commits []Commit
	PageInfo
}

type Pipeline struct {
	ID        int64     `json:"id"`
	IID       int64     `json:"iid"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Ref       string    `json:"ref"`
	SHA       string    `json:"sha"`
	WebURL    string    `json:"web_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
type PipelinePage struct {
	Pipelines []Pipeline
	PageInfo
}

type Job struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Ref        string     `json:"ref"`
	WebURL     string     `json:"web_url"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Pipeline   struct {
		ID  int64  `json:"id"`
		SHA string `json:"sha"`
	} `json:"pipeline"`
}
type JobPage struct {
	Jobs []Job
	PageInfo
}

type Client struct {
	baseURL *url.URL
	token   string
	http    *http.Client
	now     func() time.Time
	wait    func(context.Context, time.Duration) error
	jitter  func(time.Duration) time.Duration
}

// ReadTokenFile loads a personal/project/group access token or pre-issued
// installation token from a regular owner-only file.
func ReadTokenFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("GitLab token file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("cannot inspect GitLab token file")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("GitLab token file must be a regular owner-only file")
	}
	if info.Size() > 64<<10 {
		return "", errors.New("GitLab token file is too large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot read GitLab token file")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("GitLab token file is empty")
	}
	return token, nil
}

func NewClient(baseURL, token string, client *http.Client) (*Client, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, errors.New("invalid GitLab base URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("GitLab base URL must not contain credentials, query, or fragment")
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	copyClient := *client
	previousRedirect := copyClient.CheckRedirect
	copyClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && (req.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
			return errors.New("refusing cross-origin GitLab redirect")
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("too many GitLab redirects")
		}
		return nil
	}
	return &Client{baseURL: parsed, token: strings.TrimSpace(token), http: &copyClient, now: time.Now, wait: waitRetry, jitter: jitterDelay}, nil
}

func (c *Client) ListMergedMergeRequests(ctx context.Context, key RepositoryKey, opts PageOptions) (MergeRequestPage, error) {
	var items []MergeRequest
	info, err := c.readPage(ctx, key, "/merge_requests", url.Values{"state": {"merged"}, "order_by": {"updated_at"}, "sort": {"asc"}}, opts, &items)
	if err != nil {
		return MergeRequestPage{}, err
	}
	if !info.NotModified {
		filtered := items[:0]
		for _, item := range items {
			item.Title, item.Description, item.State = c.redact(item.Title), c.redact(item.Description), c.redact(item.State)
			item.TargetBranch, item.SourceBranch = c.redact(item.TargetBranch), c.redact(item.SourceBranch)
			item.MergeCommitSHA, item.WebURL = c.redact(item.MergeCommitSHA), c.redact(item.WebURL)
			if item.MergedAt != nil && strings.TrimSpace(item.MergeCommitSHA) != "" {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	return MergeRequestPage{MergeRequests: items, PageInfo: info}, nil
}

// ListIssues reads one conditional page of project issues.
func (c *Client) ListIssues(ctx context.Context, key RepositoryKey, opts PageOptions) (IssuePage, error) {
	var items []Issue
	info, err := c.readPage(ctx, key, "/issues", url.Values{"scope": {"all"}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"asc"}}, opts, &items)
	if err != nil {
		return IssuePage{}, err
	}
	for i := range items {
		item := &items[i]
		item.Title, item.Description, item.State, item.WebURL = c.redact(item.Title), c.redact(item.Description), c.redact(item.State), c.redact(item.WebURL)
		for j := range item.Labels {
			item.Labels[j] = c.redact(item.Labels[j])
		}
		if item.Milestone != nil {
			item.Milestone.Title = c.redact(item.Milestone.Title)
			item.Milestone.Description = c.redact(item.Milestone.Description)
			item.Milestone.State = c.redact(item.Milestone.State)
		}
		if item.Assignee != nil {
			item.Assignee.Username = c.redact(item.Assignee.Username)
			item.Assignee.Name = c.redact(item.Assignee.Name)
		}
	}
	return IssuePage{Issues: items, PageInfo: info}, nil
}

// ListIssueNotes reads one conditional page of human notes for an issue.
// GitLab system notes are excluded rather than represented as user comments.
func (c *Client) ListIssueNotes(ctx context.Context, key RepositoryKey, issueIID int64, opts PageOptions) (IssueNotePage, error) {
	if issueIID <= 0 {
		return IssueNotePage{}, errors.New("GitLab issue IID is required")
	}
	var items []IssueNote
	info, err := c.readPage(ctx, key, "/issues/"+strconv.FormatInt(issueIID, 10)+"/notes", url.Values{"sort": {"asc"}, "order_by": {"created_at"}}, opts, &items)
	if err != nil {
		return IssueNotePage{}, err
	}
	filtered := items[:0]
	for _, item := range items {
		if item.System {
			continue
		}
		item.Body = c.redact(item.Body)
		item.Author.Username = c.redact(item.Author.Username)
		item.Author.Name = c.redact(item.Author.Name)
		filtered = append(filtered, item)
	}
	return IssueNotePage{Notes: filtered, PageInfo: info}, nil
}

func (c *Client) ListDefaultBranchCommits(ctx context.Context, key RepositoryKey, branch string, opts PageOptions) (CommitPage, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return CommitPage{}, errors.New("default branch is required")
	}
	var items []Commit
	info, err := c.readPage(ctx, key, "/repository/commits", url.Values{"ref_name": {branch}, "order": {"asc"}}, opts, &items)
	for i := range items {
		items[i].ID, items[i].Message = c.redact(items[i].ID), c.redact(items[i].Message)
	}
	return CommitPage{Commits: items, PageInfo: info}, err
}

func (c *Client) ListPipelines(ctx context.Context, key RepositoryKey, sha string, opts PageOptions) (PipelinePage, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return PipelinePage{}, errors.New("commit SHA is required")
	}
	var items []Pipeline
	info, err := c.readPage(ctx, key, "/pipelines", url.Values{"sha": {sha}, "order_by": {"id"}, "sort": {"asc"}}, opts, &items)
	for i := range items {
		v := &items[i]
		v.Name, v.Status, v.Ref, v.SHA, v.WebURL = c.redact(v.Name), c.redact(v.Status), c.redact(v.Ref), c.redact(v.SHA), c.redact(v.WebURL)
	}
	return PipelinePage{Pipelines: items, PageInfo: info}, err
}

func (c *Client) ListPipelineJobs(ctx context.Context, key RepositoryKey, pipelineID int64, opts PageOptions) (JobPage, error) {
	if pipelineID <= 0 {
		return JobPage{}, errors.New("pipeline ID is required")
	}
	var items []Job
	info, err := c.readPage(ctx, key, "/pipelines/"+strconv.FormatInt(pipelineID, 10)+"/jobs", nil, opts, &items)
	for i := range items {
		v := &items[i]
		v.Name, v.Status, v.Ref, v.WebURL, v.Pipeline.SHA = c.redact(v.Name), c.redact(v.Status), c.redact(v.Ref), c.redact(v.WebURL), c.redact(v.Pipeline.SHA)
	}
	return JobPage{Jobs: items, PageInfo: info}, err
}

func (c *Client) redact(value string) string {
	if c != nil && c.token != "" {
		return strings.ReplaceAll(value, c.token, "[redacted]")
	}
	return value
}

func (c *Client) readPage(ctx context.Context, key RepositoryKey, suffix string, query url.Values, opts PageOptions, destination any) (PageInfo, error) {
	if c == nil || c.baseURL == nil || c.http == nil {
		return PageInfo{}, errors.New("GitLab client is not initialized")
	}
	project := strings.TrimSpace(key.Project)
	if project == "" {
		return PageInfo{}, errors.New("invalid GitLab repository key")
	}
	limit := opts.Limit
	if limit == 0 {
		limit = DefaultPageLimit
	}
	if limit < 1 || limit > MaximumPageLimit {
		return PageInfo{}, errors.New("invalid GitLab page bounds")
	}
	values := url.Values{}
	for k, vv := range query {
		values[k] = append([]string(nil), vv...)
	}
	values.Set("per_page", strconv.Itoa(limit))
	if err := applyCursor(values, opts.Cursor); err != nil {
		return PageInfo{}, err
	}
	endpoint, err := url.Parse(c.baseURL.String() + "/api/v4/projects/" + url.PathEscape(project) + suffix)
	if err != nil {
		return PageInfo{}, errors.New("invalid GitLab read request")
	}
	endpoint.RawQuery = values.Encode()
	var last error
	for attempt := 0; attempt < maximumReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return PageInfo{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return PageInfo{}, errors.New("invalid GitLab read request")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "manifest")
		if c.token != "" {
			req.Header.Set("PRIVATE-TOKEN", c.token)
		}
		if opts.ETag != "" {
			req.Header.Set("If-None-Match", opts.ETag)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			last = errors.New("GitLab read transport failed")
			if err := c.wait(ctx, c.jitter(exponentialBackoff(attempt))); err != nil {
				return PageInfo{}, err
			}
			continue
		}
		info, retry, responseErr := c.handleResponse(resp, *endpoint, destination)
		if responseErr == nil {
			return info, nil
		}
		last = responseErr
		if !retry || attempt+1 == maximumReadAttempts {
			return PageInfo{}, responseErr
		}
		delay := exponentialBackoff(attempt)
		if ErrorClassOf(responseErr) == ErrorRateLimit {
			delay = retryDelay(resp.Header, c.now())
		}
		if err := c.wait(ctx, c.jitter(delay)); err != nil {
			return PageInfo{}, err
		}
	}
	return PageInfo{}, last
}

var cursorKeys = map[string]bool{"cursor": true, "id_after": true, "id_before": true, "page": true, "page_token": true, "pagination": true, "order_by": true, "sort": true}

func applyCursor(values url.Values, cursor string) error {
	if cursor == "" {
		return nil
	}
	if len(cursor) > maximumCursorLength {
		return errors.New("invalid GitLab pagination cursor")
	}
	parsed, err := url.ParseQuery(cursor)
	if err != nil {
		return errors.New("invalid GitLab pagination cursor")
	}
	for key, vv := range parsed {
		if !cursorKeys[key] || len(vv) != 1 || strings.TrimSpace(vv[0]) == "" {
			return errors.New("invalid GitLab pagination cursor")
		}
		values.Set(key, vv[0])
	}
	return nil
}

func (c *Client) handleResponse(resp *http.Response, endpoint url.URL, destination any) (PageInfo, bool, error) {
	defer resp.Body.Close()
	info := PageInfo{ETag: resp.Header.Get("ETag")}
	if resp.StatusCode == http.StatusNotModified {
		info.NotModified = true
		return info, false, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(destination); err != nil {
			return PageInfo{}, false, errors.New("invalid GitLab read response")
		}
		next, err := nextCursor(resp.Header, endpoint)
		if err != nil {
			return PageInfo{}, false, err
		}
		info.NextCursor = next
		return info, false, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	class, retry := ErrorResponse, false
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		class = ErrorBlockedConfiguration
	case http.StatusForbidden:
		if strings.TrimSpace(resp.Header.Get("RateLimit-Remaining")) == "0" {
			class, retry = ErrorRateLimit, true
		} else {
			class = ErrorBlockedConfiguration
		}
	case http.StatusTooManyRequests:
		class, retry = ErrorRateLimit, true
	case http.StatusNotFound:
		class = ErrorBinding
	default:
		if resp.StatusCode >= 500 {
			class, retry = ErrorTransient, true
		}
	}
	return PageInfo{}, retry, &HTTPError{StatusCode: resp.StatusCode, Class: class}
}

func nextCursor(header http.Header, endpoint url.URL) (string, error) {
	for _, part := range strings.Split(header.Get("Link"), ",") {
		pieces := strings.Split(part, ";")
		if len(pieces) < 2 || !strings.Contains(strings.Join(pieces[1:], ";"), `rel="next"`) {
			continue
		}
		raw := strings.Trim(strings.TrimSpace(pieces[0]), "<>")
		parsed, err := url.Parse(raw)
		if err != nil {
			return "", errors.New("invalid GitLab pagination link")
		}
		if !parsed.IsAbs() {
			parsed = endpoint.ResolveReference(parsed)
		}
		if parsed.Scheme != endpoint.Scheme || !strings.EqualFold(parsed.Host, endpoint.Host) || parsed.Path != endpoint.Path {
			return "", errors.New("refusing cross-origin GitLab pagination link")
		}
		out := url.Values{}
		for key, vv := range parsed.Query() {
			if cursorKeys[key] && len(vv) == 1 {
				out.Set(key, vv[0])
			}
		}
		if len(out) == 0 {
			return "", errors.New("invalid GitLab pagination link")
		}
		return out.Encode(), nil
	}
	if page := strings.TrimSpace(header.Get("X-Next-Page")); page != "" {
		if _, err := strconv.Atoi(page); err != nil {
			return "", errors.New("invalid GitLab pagination header")
		}
		return url.Values{"page": {page}}.Encode(), nil
	}
	return "", nil
}

func retryDelay(header http.Header, now time.Time) time.Duration {
	if value := strings.TrimSpace(header.Get("Retry-After")); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil {
			return boundDelay(time.Duration(seconds) * time.Second)
		}
		if at, err := http.ParseTime(value); err == nil {
			return boundDelay(at.Sub(now))
		}
	}
	for _, name := range []string{"RateLimit-Reset", "RateLimit-ResetTime"} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
				return boundDelay(time.Unix(seconds, 0).Sub(now))
			}
			if at, err := http.ParseTime(value); err == nil {
				return boundDelay(at.Sub(now))
			}
		}
	}
	return time.Second
}
func boundDelay(delay time.Duration) time.Duration {
	if delay < 0 {
		return 0
	}
	if delay > maximumRetryDelay {
		return maximumRetryDelay
	}
	return delay
}
func exponentialBackoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 100 * time.Millisecond
}
func jitterDelay(delay time.Duration) time.Duration {
	delay = boundDelay(delay)
	if delay <= 0 {
		return 0
	}
	window := delay / 4
	if window > 100*time.Millisecond {
		window = 100 * time.Millisecond
	}
	return boundDelay(delay + time.Duration(rand.Int63n(int64(window)+1)))
}
func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
