package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConditionalPaginationAuthorizationAndRedaction(t *testing.T) {
	const token = "github-secret-token"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("authorization=%q", r.Header.Get("Authorization"))
		}
		if strings.Contains(r.URL.String(), token) {
			t.Error("token appeared in request URL")
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Link", `<https://api.github.test/repositories/1/pulls?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"number":7,"title":"` + token + `","body":"body ` + token + `","merged_at":"1970-01-01T00:00:01Z","updated_at":"1970-01-01T00:00:02Z","merge_commit_sha":"0123456789abcdef","html_url":"https://example/` + token + `"}]`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{})
	if err != nil || page.NextPage != 2 || page.ETag != `"v1"` || len(page.PullRequests) != 1 {
		t.Fatalf("page=%#v err=%v", page, err)
	}
	raw := page.PullRequests[0].Title + page.PullRequests[0].Body + page.PullRequests[0].HTMLURL
	if strings.Contains(raw, token) || !strings.Contains(raw, "[redacted]") {
		t.Fatalf("unredacted response=%q", raw)
	}
	unchanged, err := client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{ETag: `"v1"`})
	if err != nil || !unchanged.NotModified || requests.Load() != 2 {
		t.Fatalf("unchanged=%#v requests=%d err=%v", unchanged, requests.Load(), err)
	}
}

func TestGitHubReadErrorClassificationAndBoundedRetry(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		headers   map[string]string
		body      string
		class     ErrorClass
		wantCalls int32
	}{
		{"unauthorized", 401, nil, "", ErrorBlockedConfiguration, 1},
		{"forbidden", 403, nil, "", ErrorBlockedConfiguration, 1},
		{"primary rate", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "9999999999"}, "", ErrorPrimaryRateLimit, maximumReadAttempts},
		{"secondary rate", 403, map[string]string{"Retry-After": "0", "X-RateLimit-Remaining": "42"}, "", ErrorSecondaryRateLimit, maximumReadAttempts},
		{"secondary body", 403, map[string]string{"X-RateLimit-Remaining": "42"}, "secondary rate limit exceeded", ErrorSecondaryRateLimit, maximumReadAttempts},
		{"secondary 429", 429, map[string]string{"Retry-After": "0"}, "", ErrorSecondaryRateLimit, maximumReadAttempts},
		{"binding", 404, nil, "", ErrorBinding, 1},
		{"transient", 503, nil, "", ErrorTransient, maximumReadAttempts},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				for key, value := range test.headers {
					w.Header().Set(key, value)
				}
				w.WriteHeader(test.status)
				body := test.body
				if body == "" {
					body = "untrusted github-secret-token"
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "github-secret-token", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			var waits []time.Duration
			client.wait = func(_ context.Context, delay time.Duration) error { waits = append(waits, delay); return nil }
			client.jitter = func(delay time.Duration) time.Duration { return boundDelay(delay) }
			client.now = func() time.Time { return time.Unix(1, 0) }
			_, err = client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{})
			if ErrorClassOf(err) != test.class || calls.Load() != test.wantCalls {
				t.Fatalf("class=%q calls=%d err=%v", ErrorClassOf(err), calls.Load(), err)
			}
			if err != nil && strings.Contains(err.Error(), "github-secret-token") {
				t.Fatal("secret leaked in error")
			}
			for _, delay := range waits {
				if delay < 0 || delay > maximumRetryDelay {
					t.Fatalf("unbounded delay=%s", delay)
				}
			}
		})
	}
}

func TestReadTokenFileRequiresOwnerOnlyRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if token, err := ReadTokenFile(path); err != nil || token != "secret" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenFile(path); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("permissions err=%v", err)
	}
}

func TestClientRejectsCrossOriginRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect target contacted") }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer origin.Close()
	client, err := NewClient(origin.URL, "token", origin.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.wait = func(context.Context, time.Duration) error { return errors.New("stop retry") }
	_, err = client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{})
	if err == nil || strings.Contains(err.Error(), "token") {
		t.Fatalf("redirect err=%v", err)
	}
}
