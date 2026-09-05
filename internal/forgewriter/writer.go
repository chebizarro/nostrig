// Package forgewriter implements version-1 comment and commit-status side effects
// for Gitea, GitHub, and GitLab.
package forgewriter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

const maxScanPages = 10
const maxResponseBytes = 8 << 20

type HTTPError struct {
	Provider   string
	StatusCode int
	Class      string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("forge write failed (%s %d): %s", e.Provider, e.StatusCode, e.Class)
}

type Writer struct {
	provider   string
	baseURL    *url.URL
	token      string
	owner      string
	repository string
	http       *http.Client
	mu         sync.Mutex
	next       map[string]string
}

var _ integrationsdk.ForgeWriter = (*Writer)(nil)

func New(provider, baseURL, token, owner, repository string, client *http.Client) (*Writer, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != "gitea" && provider != "github" && provider != "gitlab" {
		return nil, errors.New("unsupported forge writer provider")
	}
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("invalid forge writer origin")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("forge writer origin must not contain credentials, query, or fragment")
	}
	owner, repository = strings.TrimSpace(owner), strings.TrimSpace(repository)
	if owner == "" || repository == "" {
		return nil, errors.New("forge writer repository is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	copyClient := *client
	previous := copyClient.CheckRedirect
	copyClient.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) > 0 && (request.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(request.URL.Host, via[0].URL.Host)) {
			return errors.New("refusing cross-origin forge writer redirect")
		}
		if previous != nil {
			return previous(request, via)
		}
		if len(via) >= 10 {
			return errors.New("too many forge writer redirects")
		}
		return nil
	}
	return &Writer{provider: provider, baseURL: parsed, token: strings.TrimSpace(token), owner: owner, repository: repository, http: &copyClient, next: map[string]string{}}, nil
}

func (w *Writer) Write(ctx context.Context, write integrationsdk.ForgeWrite) (integrationsdk.ForgeWriteReceipt, error) {
	if w == nil || w.baseURL == nil || w.http == nil {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("forge writer is not initialized")
	}
	if strings.TrimSpace(write.IdempotencyKey) == "" || write.OriginMarker != integrationsdk.OriginMarker(write.IdempotencyKey) {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("invalid forge write identity")
	}
	if write.RevisionPrecondition != nil {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("forge create does not support revision preconditions")
	}
	var payload integrationsdk.ForgeWritePayload
	if err := json.Unmarshal(write.Payload, &payload); err != nil {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("invalid forge write payload")
	}
	if strings.TrimSpace(payload.TaskID) == "" || strings.TrimSpace(payload.OperationID) == "" {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("forge write canonical IDs are required")
	}
	switch payload.Kind {
	case integrationsdk.ForgeWriteComment:
		if payload.Number <= 0 {
			return integrationsdk.ForgeWriteReceipt{}, errors.New("forge comment target is required")
		}
		return w.writeComment(ctx, write, payload)
	case integrationsdk.ForgeWriteStatus:
		if strings.TrimSpace(payload.CommitSHA) == "" || payload.State != "success" {
			return integrationsdk.ForgeWriteReceipt{}, errors.New("forge status payload is invalid")
		}
		return w.writeStatus(ctx, write, payload)
	default:
		return integrationsdk.ForgeWriteReceipt{}, errors.New("unsupported forge write kind")
	}
}

type commentRecord struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	UpdatedAt string `json:"updated_at"`
	CreatedAt string `json:"created_at"`
}
type statusRecord struct {
	ID          int64  `json:"id"`
	Context     string `json:"context"`
	Name        string `json:"name"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updated_at"`
	CreatedAt   string `json:"created_at"`
}

func (w *Writer) writeComment(ctx context.Context, write integrationsdk.ForgeWrite, payload integrationsdk.ForgeWritePayload) (integrationsdk.ForgeWriteReceipt, error) {
	path := w.commentPath(payload.Number)
	var found commentRecord
	err := w.scan(ctx, path, func(raw []byte) bool {
		var records []commentRecord
		if json.Unmarshal(raw, &records) != nil {
			return false
		}
		for _, record := range records {
			if strings.Contains(record.Body, write.OriginMarker) {
				found = record
				return true
			}
		}
		return false
	})
	if err != nil {
		return integrationsdk.ForgeWriteReceipt{}, err
	}
	if found.ID != 0 {
		return receipt(found.ID, found.UpdatedAt, found.CreatedAt), nil
	}
	body := "Manifest task " + payload.TaskID + " transitioned by operation " + payload.OperationID + ".\n\n" + write.OriginMarker
	requestBody, _ := json.Marshal(map[string]string{"body": body})
	var created commentRecord
	if err := w.request(ctx, http.MethodPost, path, "", requestBody, &created); err != nil {
		return integrationsdk.ForgeWriteReceipt{}, err
	}
	if created.ID == 0 {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("forge comment response omitted provider ID")
	}
	return receipt(created.ID, created.UpdatedAt, created.CreatedAt), nil
}

func (w *Writer) writeStatus(ctx context.Context, write integrationsdk.ForgeWrite, payload integrationsdk.ForgeWritePayload) (integrationsdk.ForgeWriteReceipt, error) {
	scanPath, postPath := w.statusPaths(payload.CommitSHA)
	description := integrationsdk.StatusDescription(write.IdempotencyKey)
	var found statusRecord
	err := w.scan(ctx, scanPath, func(raw []byte) bool {
		var records []statusRecord
		if json.Unmarshal(raw, &records) != nil {
			return false
		}
		for _, record := range records {
			contextName := record.Context
			if contextName == "" {
				contextName = record.Name
			}
			if integrationsdk.IsManifestStatusEcho(contextName, record.Description) && record.Description == description {
				found = record
				return true
			}
		}
		return false
	})
	if err != nil {
		return integrationsdk.ForgeWriteReceipt{}, err
	}
	if found.ID != 0 {
		return receipt(found.ID, found.UpdatedAt, found.CreatedAt), nil
	}
	values := map[string]string{"state": "success", "description": description}
	if w.provider == "gitlab" {
		values["name"] = integrationsdk.ManifestStatusContext
	} else {
		values["context"] = integrationsdk.ManifestStatusContext
	}
	requestBody, _ := json.Marshal(values)
	var created statusRecord
	if err := w.request(ctx, http.MethodPost, postPath, "", requestBody, &created); err != nil {
		return integrationsdk.ForgeWriteReceipt{}, err
	}
	if created.ID == 0 {
		return integrationsdk.ForgeWriteReceipt{}, errors.New("forge status response omitted provider ID")
	}
	return receipt(created.ID, created.UpdatedAt, created.CreatedAt), nil
}

func receipt(id int64, updated, created string) integrationsdk.ForgeWriteReceipt {
	revision := strings.TrimSpace(updated)
	if revision == "" {
		revision = strings.TrimSpace(created)
	}
	if revision == "" {
		revision = strconv.FormatInt(id, 10)
	}
	return integrationsdk.ForgeWriteReceipt{ProviderID: strconv.FormatInt(id, 10), ProviderRevision: revision}
}

func (w *Writer) commentPath(number int64) string {
	switch w.provider {
	case "gitlab":
		return "/api/v4/projects/" + url.PathEscape(w.owner+"/"+w.repository) + "/merge_requests/" + strconv.FormatInt(number, 10) + "/notes"
	default:
		return "/repos/" + url.PathEscape(w.owner) + "/" + url.PathEscape(w.repository) + "/issues/" + strconv.FormatInt(number, 10) + "/comments"
	}
}
func (w *Writer) statusPaths(sha string) (string, string) {
	sha = url.PathEscape(strings.TrimSpace(sha))
	switch w.provider {
	case "gitlab":
		return "/api/v4/projects/" + url.PathEscape(w.owner+"/"+w.repository) + "/repository/commits/" + sha + "/statuses", "/api/v4/projects/" + url.PathEscape(w.owner+"/"+w.repository) + "/statuses/" + sha
	case "github":
		return "/repos/" + url.PathEscape(w.owner) + "/" + url.PathEscape(w.repository) + "/commits/" + sha + "/statuses", "/repos/" + url.PathEscape(w.owner) + "/" + url.PathEscape(w.repository) + "/statuses/" + sha
	default:
		path := "/repos/" + url.PathEscape(w.owner) + "/" + url.PathEscape(w.repository) + "/statuses/" + sha
		return path, path
	}
}

func (w *Writer) scan(ctx context.Context, path string, match func([]byte) bool) error {
	query := "per_page=100"
	for page := 0; page < maxScanPages; page++ {
		var raw json.RawMessage
		if err := w.request(ctx, http.MethodGet, path, query, nil, &raw); err != nil {
			return err
		}
		if match(raw) {
			return nil
		}
		next, err := w.nextQuery(path, query)
		if err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		query = next
	}
	return errors.New("forge marker scan pagination limit exceeded")
}

func (w *Writer) nextQuery(path, current string) (string, error) {
	key := path + "?" + current
	w.mu.Lock()
	next := w.next[key]
	delete(w.next, key)
	w.mu.Unlock()
	return next, nil
}

func (w *Writer) request(ctx context.Context, method, path, query string, body []byte, destination any) error {
	endpoint, err := url.Parse(w.baseURL.String() + path)
	if err != nil {
		return errors.New("invalid forge write request")
	}
	endpoint.RawQuery = query
	for attempt := 0; attempt < 3; attempt++ {
		request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bytes.NewReader(body))
		if err != nil {
			return errors.New("invalid forge write request")
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("User-Agent", "manifest")
		switch w.provider {
		case "gitea":
			if w.token != "" {
				request.Header.Set("Authorization", "token "+w.token)
			}
		case "github":
			if w.token != "" {
				request.Header.Set("Authorization", "Bearer "+w.token)
				request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
			}
		case "gitlab":
			if w.token != "" {
				request.Header.Set("PRIVATE-TOKEN", w.token)
			}
		}
		response, err := w.http.Do(request)
		if err != nil {
			if attempt < 2 {
				if wait(ctx, time.Duration(1<<attempt)*100*time.Millisecond) != nil {
					return ctx.Err()
				}
				continue
			}
			return errors.New("forge write transport failed")
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
		response.Body.Close()
		if readErr != nil {
			return errors.New("forge write response failed")
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			if method == http.MethodGet {
				w.rememberNext(path, query, response.Header, *endpoint)
			}
			if destination != nil && len(bytes.TrimSpace(raw)) != 0 {
				if target, ok := destination.(*json.RawMessage); ok {
					*target = append((*target)[:0], raw...)
				} else if json.Unmarshal(raw, destination) != nil {
					return errors.New("invalid forge write response")
				}
			}
			return nil
		}
		class := "response_failure"
		retry := false
		switch response.StatusCode {
		case 401, 403:
			class = "blocked_configuration"
		case 404:
			class = "binding_failure"
		case 409, 412:
			class = "revision_conflict"
		case 429:
			class = "rate_limit"
			retry = true
		default:
			if response.StatusCode >= 500 {
				class = "transient"
				retry = true
			}
		}
		if retry && attempt < 2 {
			if wait(ctx, time.Duration(1<<attempt)*100*time.Millisecond) != nil {
				return ctx.Err()
			}
			continue
		}
		return &HTTPError{Provider: w.provider, StatusCode: response.StatusCode, Class: class}
	}
	return errors.New("forge write failed")
}

func (w *Writer) rememberNext(path, query string, header http.Header, endpoint url.URL) {
	next := ""
	for _, part := range strings.Split(header.Get("Link"), ",") {
		pieces := strings.Split(part, ";")
		if len(pieces) < 2 || !strings.Contains(strings.Join(pieces[1:], ";"), `rel="next"`) {
			continue
		}
		parsed, err := url.Parse(strings.Trim(strings.TrimSpace(pieces[0]), "<>"))
		if err != nil {
			continue
		}
		if !parsed.IsAbs() {
			parsed = endpoint.ResolveReference(parsed)
		}
		if parsed.Scheme != endpoint.Scheme || !strings.EqualFold(parsed.Host, endpoint.Host) || parsed.Path != endpoint.Path {
			continue
		}
		next = parsed.RawQuery
		break
	}
	if next == "" {
		if page := strings.TrimSpace(header.Get("X-Next-Page")); page != "" {
			values, err := url.ParseQuery(query)
			if err == nil {
				values.Set("page", page)
				next = values.Encode()
			}
		}
	}
	w.mu.Lock()
	w.next[path+"?"+query] = next
	w.mu.Unlock()
}
func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
