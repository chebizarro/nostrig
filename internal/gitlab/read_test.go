package gitlab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadTokenFileRequiresOwnerOnlyRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadTokenFile(path)
	if err != nil || got != "secret" {
		t.Fatalf("token=%q err=%v", got, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenFile(path); err == nil {
		t.Fatal("world-readable token accepted")
	}
}

func TestClientPrivateTokenRedactionETagAndKeysetCursor(t *testing.T) {
	const token = "super-secret-token"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("PRIVATE-TOKEN") != token {
			t.Errorf("PRIVATE-TOKEN=%q", r.Header.Get("PRIVATE-TOKEN"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header")
		}
		if strings.Contains(r.URL.String(), token) {
			t.Error("token appeared in URL")
		}
		if !strings.Contains(r.URL.EscapedPath(), "owner%2Frepo") {
			t.Errorf("project path=%q", r.URL.EscapedPath())
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"v1"`)
		if r.URL.Query().Get("id_after") == "7" {
			if r.Header.Get("If-None-Match") != `"v1"` {
				t.Errorf("If-None-Match=%q", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Link", "<"+serverURL(r)+r.URL.Path+"?state=merged&id_after=7>; rel=\"next\"")
		_, _ = w.Write([]byte(`[{"iid":1,"title":"` + token + `","description":"` + token + `","merged_at":"1970-01-01T00:00:01Z","updated_at":"1970-01-01T00:00:01Z","merge_commit_sha":"0123456789012345678901234567890123456789","web_url":"https://example/` + token + `"}]`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	first, err := client.ListMergedMergeRequests(context.Background(), RepositoryKey{Project: "owner/repo"}, PageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.NextCursor != "id_after=7" || first.ETag != `"v1"` {
		t.Fatalf("page=%#v", first.PageInfo)
	}
	raw := first.MergeRequests[0].Title + first.MergeRequests[0].Description + first.MergeRequests[0].WebURL
	if strings.Contains(raw, token) {
		t.Fatal("response retained token")
	}
	second, err := client.ListMergedMergeRequests(context.Background(), RepositoryKey{Project: "owner/repo"}, PageOptions{Cursor: first.NextCursor, ETag: first.ETag})
	if err != nil || !second.NotModified {
		t.Fatalf("second=%#v err=%v", second.PageInfo, err)
	}
	if requests != 2 {
		t.Fatalf("requests=%d", requests)
	}
}

func serverURL(r *http.Request) string { return "http://" + r.Host }

func TestClientClassifiesResponses(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		remaining string
		class     ErrorClass
	}{{"unauthorized", 401, "", ErrorBlockedConfiguration}, {"forbidden", 403, "", ErrorBlockedConfiguration}, {"rate forbidden", 403, "0", ErrorRateLimit}, {"rate", 429, "", ErrorRateLimit}, {"missing", 404, "", ErrorBinding}, {"server", 500, "", ErrorTransient}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.remaining != "" {
					w.Header().Set("RateLimit-Remaining", test.remaining)
				}
				if test.class == ErrorRateLimit {
					w.Header().Set("Retry-After", "0")
				}
				w.WriteHeader(test.status)
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "token", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			client.wait = func(context.Context, time.Duration) error { return nil }
			client.jitter = func(time.Duration) time.Duration { return 0 }
			_, err = client.ListMergedMergeRequests(context.Background(), RepositoryKey{Project: "owner/repo"}, PageOptions{})
			if ErrorClassOf(err) != test.class {
				t.Fatalf("class=%q err=%v", ErrorClassOf(err), err)
			}
		})
	}
}

func TestClientRejectsCrossOriginRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("cross-origin server contacted") }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
	defer server.Close()
	client, err := NewClient(server.URL, "token", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.wait = func(context.Context, time.Duration) error { return errors.New("stop") }
	_, err = client.ListMergedMergeRequests(context.Background(), RepositoryKey{Project: "owner/repo"}, PageOptions{})
	if err == nil {
		t.Fatal("cross-origin redirect accepted")
	}
	if strings.Contains(err.Error(), "token") {
		t.Fatal("error exposed token")
	}
}

func TestClientRejectsCrossOriginPaginationLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Link", `<https://evil.example/api/v4/projects/x/merge_requests?id_after=2>; rel="next"`)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "token", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.ListMergedMergeRequests(context.Background(), RepositoryKey{Project: "owner/repo"}, PageOptions{})
	if err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("err=%v", err)
	}
}

func TestCursorRejectsCredentialQueryKeys(t *testing.T) {
	values := map[string][]string{}
	if err := applyCursor(values, "private_token=secret"); err == nil {
		t.Fatal("credential cursor accepted")
	}
}
