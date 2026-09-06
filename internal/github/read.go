// Package github implements the read-only GitHub REST boundary used by
// development automation observation sources.
package github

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
)

type ErrorClass string

const (
	ErrorBlockedConfiguration ErrorClass = "blocked_configuration"
	ErrorPrimaryRateLimit     ErrorClass = "primary_rate_limit"
	ErrorSecondaryRateLimit   ErrorClass = "secondary_rate_limit"
	ErrorBinding              ErrorClass = "binding_failure"
	ErrorTransient            ErrorClass = "transient"
	ErrorResponse             ErrorClass = "response_failure"
)

type HTTPError struct {
	StatusCode int
	Class      ErrorClass
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("GitHub read failed (%d): %s", e.StatusCode, e.Class)
}

func ErrorClassOf(err error) ErrorClass {
	var value *HTTPError
	if errors.As(err, &value) {
		return value.Class
	}
	return ""
}

type RepositoryKey struct{ Owner, Repo string }
type PageOptions struct {
	Page, Limit int
	ETag        string
}
type PageInfo struct {
	ETag        string
	NotModified bool
	NextPage    int
}

type PullRequest struct {
	Number         int64      `json:"number"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	State          string     `json:"state"`
	MergedAt       *time.Time `json:"merged_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	HTMLURL        string     `json:"html_url"`
	Base           struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
}
type PullRequestPage struct {
	PullRequests []PullRequest
	PageInfo
}

type IssueLabel struct {
	Name string `json:"name"`
}
type IssueMilestone struct {
	Number      int64      `json:"number"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	DueOn       *time.Time `json:"due_on"`
}
type IssueUser struct {
	Login string `json:"login"`
}
type Issue struct {
	Number      int64           `json:"number"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	State       string          `json:"state"`
	Labels      []IssueLabel    `json:"labels"`
	Milestone   *IssueMilestone `json:"milestone"`
	Assignee    *IssueUser      `json:"assignee"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	HTMLURL     string          `json:"html_url"`
	PullRequest json.RawMessage `json:"pull_request"`
}
type IssuePage struct {
	Issues []Issue
	PageInfo
}
type IssueComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      IssueUser `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	HTMLURL   string    `json:"html_url"`
}
type IssueCommentPage struct {
	Comments []IssueComment
	PageInfo
}

type Commit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Date time.Time `json:"date"`
		} `json:"author"`
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}
type CommitPage struct {
	Commits []Commit
	PageInfo
}

type CheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	DetailsURL  string     `json:"details_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}
type CheckRunPage struct {
	CheckRuns []CheckRun
	PageInfo
}

type CommitStatus struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	Context     string    `json:"context"`
	Description string    `json:"description"`
	TargetURL   string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}
type CommitStatusPage struct {
	Statuses []CommitStatus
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

// ReadTokenFile loads a fine-grained PAT or pre-issued GitHub App installation
// token from a regular owner-only file. App token exchange is out of scope.
func ReadTokenFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("GitHub token file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("cannot inspect GitHub token file")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("GitHub token file must be a regular owner-only file")
	}
	if info.Size() > 64<<10 {
		return "", errors.New("GitHub token file is too large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot read GitHub token file")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("GitHub token file is empty")
	}
	return token, nil
}

func NewClient(baseURL, token string, client *http.Client) (*Client, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, errors.New("invalid GitHub base URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("GitHub base URL must not contain credentials, query, or fragment")
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	copyClient := *client
	previousRedirect := copyClient.CheckRedirect
	copyClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && (req.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
			return errors.New("refusing cross-origin GitHub redirect")
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("too many GitHub redirects")
		}
		return nil
	}
	return &Client{baseURL: parsed, token: strings.TrimSpace(token), http: &copyClient, now: time.Now, wait: waitRetry, jitter: jitterDelay}, nil
}

func (c *Client) ListMergedPullRequests(ctx context.Context, key RepositoryKey, opts PageOptions) (PullRequestPage, error) {
	var items []PullRequest
	info, err := c.readPage(ctx, key, "/pulls", url.Values{"state": {"closed"}, "sort": {"updated"}, "direction": {"asc"}}, opts, &items)
	if err != nil {
		return PullRequestPage{}, err
	}
	if !info.NotModified {
		filtered := items[:0]
		for _, item := range items {
			item.Title, item.Body = c.redact(item.Title), c.redact(item.Body)
			item.State, item.MergeCommitSHA, item.HTMLURL = c.redact(item.State), c.redact(item.MergeCommitSHA), c.redact(item.HTMLURL)
			item.Base.Ref, item.Head.Ref = c.redact(item.Base.Ref), c.redact(item.Head.Ref)
			if item.MergedAt != nil && strings.TrimSpace(item.MergeCommitSHA) != "" {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	return PullRequestPage{PullRequests: items, PageInfo: info}, nil
}

// ListIssues reads one conditional page of repository issues. GitHub's issues
// endpoint also returns pull requests; those are removed before the page is
// exposed to import callers.
func (c *Client) ListIssues(ctx context.Context, key RepositoryKey, state string, opts PageOptions) (IssuePage, error) {
	state = strings.ToLower(strings.TrimSpace(state))
	if state == "" {
		state = "all"
	}
	if state != "all" && state != "open" && state != "closed" {
		return IssuePage{}, errors.New("GitHub issue state must be all, open, or closed")
	}
	var items []Issue
	info, err := c.readPage(ctx, key, "/issues", url.Values{"state": {state}, "sort": {"created"}, "direction": {"asc"}}, opts, &items)
	if err != nil {
		return IssuePage{}, err
	}
	if !info.NotModified {
		filtered := items[:0]
		for _, item := range items {
			if len(item.PullRequest) != 0 && string(item.PullRequest) != "null" {
				continue
			}
			item.Title, item.Body, item.State, item.HTMLURL = c.redact(item.Title), c.redact(item.Body), c.redact(item.State), c.redact(item.HTMLURL)
			for i := range item.Labels {
				item.Labels[i].Name = c.redact(item.Labels[i].Name)
			}
			if item.Milestone != nil {
				item.Milestone.Title = c.redact(item.Milestone.Title)
				item.Milestone.Description = c.redact(item.Milestone.Description)
				item.Milestone.State = c.redact(item.Milestone.State)
			}
			if item.Assignee != nil {
				item.Assignee.Login = c.redact(item.Assignee.Login)
			}
			filtered = append(filtered, item)
		}
		items = filtered
	}
	return IssuePage{Issues: items, PageInfo: info}, nil
}

// ListIssueComments reads one conditional page of comments for an issue.
func (c *Client) ListIssueComments(ctx context.Context, key RepositoryKey, issueNumber int64, opts PageOptions) (IssueCommentPage, error) {
	if issueNumber <= 0 {
		return IssueCommentPage{}, errors.New("GitHub issue number is required")
	}
	var items []IssueComment
	info, err := c.readPage(ctx, key, "/issues/"+strconv.FormatInt(issueNumber, 10)+"/comments", nil, opts, &items)
	for i := range items {
		items[i].Body = c.redact(items[i].Body)
		items[i].User.Login = c.redact(items[i].User.Login)
		items[i].HTMLURL = c.redact(items[i].HTMLURL)
	}
	return IssueCommentPage{Comments: items, PageInfo: info}, err
}

func (c *Client) ListDefaultBranchCommits(ctx context.Context, key RepositoryKey, branch string, opts PageOptions) (CommitPage, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return CommitPage{}, errors.New("default branch is required")
	}
	var items []Commit
	info, err := c.readPage(ctx, key, "/commits", url.Values{"sha": {branch}}, opts, &items)
	for i := range items {
		items[i].SHA, items[i].Commit.Message = c.redact(items[i].SHA), c.redact(items[i].Commit.Message)
	}
	return CommitPage{Commits: items, PageInfo: info}, err
}

func (c *Client) ListCheckRuns(ctx context.Context, key RepositoryKey, sha string, opts PageOptions) (CheckRunPage, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return CheckRunPage{}, errors.New("commit SHA is required")
	}
	var response struct {
		CheckRuns []CheckRun `json:"check_runs"`
	}
	info, err := c.readPage(ctx, key, "/commits/"+url.PathEscape(sha)+"/check-runs", nil, opts, &response)
	for i := range response.CheckRuns {
		value := &response.CheckRuns[i]
		value.Name, value.HeadSHA, value.Status = c.redact(value.Name), c.redact(value.HeadSHA), c.redact(value.Status)
		value.Conclusion, value.DetailsURL = c.redact(value.Conclusion), c.redact(value.DetailsURL)
	}
	return CheckRunPage{CheckRuns: response.CheckRuns, PageInfo: info}, err
}

func (c *Client) ListCommitStatuses(ctx context.Context, key RepositoryKey, sha string, opts PageOptions) (CommitStatusPage, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return CommitStatusPage{}, errors.New("commit SHA is required")
	}
	var items []CommitStatus
	info, err := c.readPage(ctx, key, "/commits/"+url.PathEscape(sha)+"/statuses", nil, opts, &items)
	for i := range items {
		value := &items[i]
		value.State, value.Context = c.redact(value.State), c.redact(value.Context)
		value.Description, value.TargetURL = c.redact(value.Description), c.redact(value.TargetURL)
	}
	return CommitStatusPage{Statuses: items, PageInfo: info}, err
}

func (c *Client) redact(value string) string {
	if c != nil && c.token != "" {
		return strings.ReplaceAll(value, c.token, "[redacted]")
	}
	return value
}

func normalizePage(opts PageOptions) (int, int, error) {
	page, limit := opts.Page, opts.Limit
	if page == 0 {
		page = 1
	}
	if limit == 0 {
		limit = DefaultPageLimit
	}
	if page < 1 || limit < 1 || limit > MaximumPageLimit {
		return 0, 0, errors.New("invalid GitHub page bounds")
	}
	return page, limit, nil
}

func (c *Client) readPage(ctx context.Context, key RepositoryKey, suffix string, query url.Values, opts PageOptions, destination any) (PageInfo, error) {
	if c == nil || c.baseURL == nil || c.http == nil {
		return PageInfo{}, errors.New("GitHub client is not initialized")
	}
	owner, repo := strings.TrimSpace(key.Owner), strings.TrimSpace(key.Repo)
	if owner == "" || repo == "" {
		return PageInfo{}, errors.New("invalid GitHub repository key")
	}
	page, limit, err := normalizePage(opts)
	if err != nil {
		return PageInfo{}, err
	}
	if query == nil {
		query = url.Values{}
	} else {
		copyValues := url.Values{}
		for key, values := range query {
			copyValues[key] = append([]string(nil), values...)
		}
		query = copyValues
	}
	query.Set("page", strconv.Itoa(page))
	query.Set("per_page", strconv.Itoa(limit))
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + suffix
	endpoint.RawQuery = query.Encode()
	var last error
	for attempt := 0; attempt < maximumReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return PageInfo{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return PageInfo{}, errors.New("invalid GitHub read request")
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "manifest")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if opts.ETag != "" {
			req.Header.Set("If-None-Match", opts.ETag)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			last = errors.New("GitHub read transport failed")
			if err := c.wait(ctx, c.jitter(exponentialBackoff(attempt))); err != nil {
				return PageInfo{}, err
			}
			continue
		}
		info, retry, responseErr := handleResponse(resp, page, destination)
		if responseErr == nil {
			return info, nil
		}
		last = responseErr
		if !retry || attempt+1 == maximumReadAttempts {
			return PageInfo{}, responseErr
		}
		delay := exponentialBackoff(attempt)
		class := ErrorClassOf(responseErr)
		if class == ErrorSecondaryRateLimit {
			delay = retryAfter(resp.Header.Get("Retry-After"), c.now())
		}
		if class == ErrorPrimaryRateLimit {
			delay = resetAfter(resp.Header.Get("X-RateLimit-Reset"), c.now())
		}
		if err := c.wait(ctx, c.jitter(delay)); err != nil {
			return PageInfo{}, err
		}
	}
	return PageInfo{}, last
}

func handleResponse(resp *http.Response, page int, destination any) (PageInfo, bool, error) {
	defer resp.Body.Close()
	info := PageInfo{ETag: resp.Header.Get("ETag")}
	if resp.StatusCode == http.StatusNotModified {
		info.NotModified = true
		return info, false, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(destination); err != nil {
			return PageInfo{}, false, errors.New("invalid GitHub read response")
		}
		info.NextPage = parseNextPage(resp.Header.Get("Link"), page)
		return info, false, nil
	}
	limited, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	bodyClass := strings.ToLower(string(limited))
	class, retry := ErrorResponse, false
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		class = ErrorBlockedConfiguration
	case http.StatusForbidden:
		switch {
		case strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0":
			class, retry = ErrorPrimaryRateLimit, true
		case strings.TrimSpace(resp.Header.Get("Retry-After")) != "" || strings.Contains(bodyClass, "secondary rate limit") || strings.Contains(bodyClass, "abuse detection"):
			class, retry = ErrorSecondaryRateLimit, true
		default:
			class = ErrorBlockedConfiguration
		}
	case http.StatusTooManyRequests:
		class, retry = ErrorSecondaryRateLimit, true
	case http.StatusNotFound:
		class = ErrorBinding
	default:
		if resp.StatusCode >= 500 {
			class, retry = ErrorTransient, true
		}
	}
	return PageInfo{}, retry, &HTTPError{StatusCode: resp.StatusCode, Class: class}
}

func parseNextPage(link string, current int) int {
	for _, part := range strings.Split(link, ",") {
		pieces := strings.Split(part, ";")
		if len(pieces) < 2 || !strings.Contains(pieces[1], `rel="next"`) {
			continue
		}
		raw := strings.Trim(strings.TrimSpace(pieces[0]), "<>")
		parsed, err := url.Parse(raw)
		if err != nil {
			continue
		}
		next, _ := strconv.Atoi(parsed.Query().Get("page"))
		if next > current {
			return next
		}
	}
	return 0
}

func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
		return boundDelay(time.Duration(seconds) * time.Second)
	}
	if at, err := http.ParseTime(value); err == nil {
		return boundDelay(at.Sub(now))
	}
	return time.Second
}
func resetAfter(value string, now time.Time) time.Duration {
	seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return time.Second
	}
	return boundDelay(time.Unix(seconds, 0).Sub(now))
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
