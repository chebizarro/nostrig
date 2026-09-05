package gitea

import (
	"context"
	"encoding/json"
	"errors"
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
	maximumRetryAfter   = 30 * time.Second
)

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
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Base   struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	HTMLURL        string     `json:"html_url"`
}
type PullRequestPage struct {
	PullRequests []PullRequest
	PageInfo
}

type Commit struct {
	SHA       string    `json:"sha"`
	CreatedAt time.Time `json:"created_at"`
	Commit    struct {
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

type CommitStatus struct {
	ID          int64     `json:"id"`
	State       string    `json:"status"`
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

// ReadTokenFile loads a forge token from a regular owner-only file. The token
// value is never included in returned errors.
func ReadTokenFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("Gitea token file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("cannot inspect Gitea token file")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("Gitea token file must be a regular owner-only file")
	}
	if info.Size() > 64<<10 {
		return "", errors.New("Gitea token file is too large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot read Gitea token file")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("Gitea token file is empty")
	}
	return token, nil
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
			item.Title = c.redact(item.Title)
			item.Body = c.redact(item.Body)
			item.Base.Ref = c.redact(item.Base.Ref)
			item.Head.Ref = c.redact(item.Head.Ref)
			item.State = c.redact(item.State)
			item.MergeCommitSHA = c.redact(item.MergeCommitSHA)
			item.HTMLURL = c.redact(item.HTMLURL)
			if item.Merged && strings.TrimSpace(item.MergeCommitSHA) != "" {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	return PullRequestPage{PullRequests: items, PageInfo: info}, nil
}

func (c *Client) ListDefaultBranchCommits(ctx context.Context, key RepositoryKey, branch string, opts PageOptions) (CommitPage, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return CommitPage{}, errors.New("default branch is required")
	}
	var items []Commit
	info, err := c.readPage(ctx, key, "/commits", url.Values{"sha": {branch}}, opts, &items)
	for i := range items {
		items[i].SHA = c.redact(items[i].SHA)
		items[i].Commit.Message = c.redact(items[i].Commit.Message)
	}
	return CommitPage{Commits: items, PageInfo: info}, err
}

func (c *Client) ListCommitStatuses(ctx context.Context, key RepositoryKey, sha string, opts PageOptions) (CommitStatusPage, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return CommitStatusPage{}, errors.New("commit SHA is required")
	}
	var items []CommitStatus
	info, err := c.readPage(ctx, key, "/statuses/"+url.PathEscape(sha), nil, opts, &items)
	for i := range items {
		items[i].State = c.redact(items[i].State)
		items[i].Context = c.redact(items[i].Context)
		items[i].Description = c.redact(items[i].Description)
		items[i].TargetURL = c.redact(items[i].TargetURL)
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
		return 0, 0, errors.New("invalid Gitea page bounds")
	}
	return page, limit, nil
}

func (c *Client) readPage(ctx context.Context, key RepositoryKey, suffix string, query url.Values, opts PageOptions, destination any) (PageInfo, error) {
	if c == nil || c.baseURL == nil || c.http == nil {
		return PageInfo{}, errors.New("Gitea client is not initialized")
	}
	owner, repo := strings.TrimSpace(key.Owner), strings.TrimSpace(key.Repo)
	if owner == "" || repo == "" {
		return PageInfo{}, errors.New("invalid Gitea repository key")
	}
	page, limit, err := normalizePage(opts)
	if err != nil {
		return PageInfo{}, err
	}
	if query == nil {
		query = url.Values{}
	} else {
		clone := url.Values{}
		for k, v := range query {
			clone[k] = append([]string(nil), v...)
		}
		query = clone
	}
	query.Set("page", strconv.Itoa(page))
	query.Set("limit", strconv.Itoa(limit))
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + suffix
	endpoint.RawQuery = query.Encode()
	var last error
	for attempt := 0; attempt < maximumReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return PageInfo{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return PageInfo{}, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "manifest")
		if c.token != "" {
			req.Header.Set("Authorization", "token "+c.token)
		}
		if opts.ETag != "" {
			req.Header.Set("If-None-Match", opts.ETag)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			last = errors.New("Gitea read transport failed")
			if err := waitRetry(ctx, backoff(attempt)); err != nil {
				return PageInfo{}, err
			}
			continue
		}
		info, retry, decodeErr := handleReadResponse(resp, page, destination)
		if decodeErr == nil {
			return info, nil
		}
		last = decodeErr
		if !retry || attempt+1 == maximumReadAttempts {
			return PageInfo{}, decodeErr
		}
		delay := backoff(attempt)
		if resp.StatusCode == http.StatusTooManyRequests {
			delay = retryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		if err := waitRetry(ctx, delay); err != nil {
			return PageInfo{}, err
		}
	}
	return PageInfo{}, last
}

func handleReadResponse(resp *http.Response, page int, destination any) (PageInfo, bool, error) {
	defer resp.Body.Close()
	info := PageInfo{ETag: resp.Header.Get("ETag")}
	if resp.StatusCode == http.StatusNotModified {
		info.NotModified = true
		return info, false, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(destination); err != nil {
			return PageInfo{}, false, errors.New("invalid Gitea read response")
		}
		if next := parseNextPage(resp.Header.Get("Link")); next > page {
			info.NextPage = next
		}
		return info, false, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	message, retry := "Gitea read failed", false
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		message = "Gitea authorization configuration is blocked"
	case http.StatusNotFound:
		message = "Gitea repository binding was not found"
	case http.StatusTooManyRequests:
		message, retry = "Gitea rate limit exceeded", true
	default:
		if resp.StatusCode >= 500 {
			message, retry = "Gitea transient server failure", true
		}
	}
	return PageInfo{}, retry, &HTTPError{StatusCode: resp.StatusCode, Message: message}
}

func parseNextPage(link string) int {
	for _, part := range strings.Split(link, ",") {
		pieces := strings.Split(part, ";")
		if len(pieces) < 2 || !strings.Contains(pieces[1], `rel="next"`) {
			continue
		}
		raw := strings.Trim(strings.TrimSpace(pieces[0]), "<>")
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		n, _ := strconv.Atoi(u.Query().Get("page"))
		if n > 0 {
			return n
		}
	}
	return 0
}
func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
		d := time.Duration(seconds) * time.Second
		if d < 0 {
			return 0
		}
		if d > maximumRetryAfter {
			return maximumRetryAfter
		}
		return d
	}
	if at, err := http.ParseTime(value); err == nil {
		d := at.Sub(now)
		if d < 0 {
			return 0
		}
		if d > maximumRetryAfter {
			return maximumRetryAfter
		}
		return d
	}
	return time.Second
}
func backoff(attempt int) time.Duration {
	base := time.Duration(1<<attempt) * 100 * time.Millisecond
	return base + time.Duration(rand.Int63n(int64(base/2)+1))
}
func waitRetry(ctx context.Context, delay time.Duration) error {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
