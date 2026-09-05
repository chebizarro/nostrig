package gitea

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
)

func TestConditionalPaginatedReadAnd304(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("method=%s", r.Method)
		}
		if r.URL.Path != "/api/v1/repos/o/r/pulls" {
			t.Errorf("path=%s", r.URL.Path)
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.URL.Query().Get("page") != "1" || r.URL.Query().Get("limit") != "2" {
			t.Errorf("query=%s", r.URL.RawQuery)
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Link", `<`+serverURL(r)+`?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"number":1,"title":"secret","merged":true,"merge_commit_sha":"abcdef0"}]`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.PullRequests) != 1 || page.PullRequests[0].Title != "[redacted]" || page.NextPage != 2 || page.ETag != `"v1"` {
		t.Fatalf("page=%+v", page)
	}
	unchanged, err := client.ListMergedPullRequests(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, PageOptions{Limit: 2, ETag: `"v1"`})
	if err != nil || !unchanged.NotModified {
		t.Fatalf("304=%+v err=%v", unchanged, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests=%d", requests.Load())
	}
}
func serverURL(r *http.Request) string { return "http://" + r.Host + r.URL.Path }

func TestReadClassifiesErrorsRetriesAndRedacts(t *testing.T) {
	for _, code := range []int{401, 403, 404} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "SECRET-TOKEN", code) }))
			defer server.Close()
			client, _ := NewClient(server.URL, "SECRET-TOKEN", server.Client())
			_, err := client.ListDefaultBranchCommits(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, "main", PageOptions{})
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != code {
				t.Fatalf("err=%v", err)
			}
			if strings.Contains(err.Error(), "SECRET-TOKEN") {
				t.Fatal("token leaked")
			}
		})
	}
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			if n == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(429)
			} else {
				w.WriteHeader(503)
			}
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "", server.Client())
	if _, err := client.ListDefaultBranchCommits(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, "main", PageOptions{}); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts=%d", attempts.Load())
	}
}

func TestReadCancellationAndTokenFilePermissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	client, _ := NewClient(server.URL, "", server.Client())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ListDefaultBranchCommits(ctx, RepositoryKey{Owner: "o", Repo: "r"}, "main", PageOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("top-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	token, err := ReadTokenFile(path)
	if err != nil || token != "top-secret" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenFile(path); err == nil || strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("permission/redaction err=%v", err)
	}
}

func TestReadNetworkBoundaryRejectsUnconfiguredDestination(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer origin.Close()
	client, _ := NewClient(origin.URL, "secret", origin.Client())
	_, err := client.ListDefaultBranchCommits(context.Background(), RepositoryKey{Owner: "o", Repo: "r"}, "main", PageOptions{})
	if err == nil {
		t.Fatal("expected cross-origin redirect rejection")
	}
	if reached.Load() {
		t.Fatal("read reached an unconfigured HTTP destination")
	}
}
