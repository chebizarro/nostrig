package forgewriter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/integrationsdk/conformance"
)

const writerSecret = "writer-owner-secret"
const writerSHA = "0123456789012345678901234567890123456789"

type writerDriver struct {
	mu       sync.Mutex
	provider string
	server   *httptest.Server
	writer   *Writer
	fail     bool
	comments []commentRecord
	statuses []statusRecord
	posts    map[string]int
	bodies   []string
}

func newWriterDriver(t *testing.T, provider string) *writerDriver {
	t.Helper()
	d := &writerDriver{provider: provider, posts: map[string]int{}}
	d.server = httptest.NewServer(http.HandlerFunc(d.serveHTTP))
	writer, err := New(provider, d.server.URL, writerSecret, "owner", "repo", d.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	d.writer = writer
	return d
}
func (d *writerDriver) Writer() integrationsdk.ForgeWriter { return d.writer }
func (d *writerDriver) Write(kind string) integrationsdk.ForgeWrite {
	payload := integrationsdk.ForgeWritePayload{Kind: kind, TaskID: "MANIFEST-42", OperationID: strings.Repeat("a", 64), Number: 12, CommitSHA: writerSHA, State: "success"}
	raw, _ := json.Marshal(payload)
	key := "magic:" + strings.Repeat("b", 64)
	return integrationsdk.ForgeWrite{IdempotencyKey: key, OriginMarker: integrationsdk.OriginMarker(key), Payload: raw}
}
func (d *writerDriver) PostCount(kind string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.posts[kind]
}
func (d *writerDriver) PostedBodies() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.bodies...)
}
func (d *writerDriver) SetFailure(value bool) { d.mu.Lock(); defer d.mu.Unlock(); d.fail = value }
func (d *writerDriver) Secret() string        { return writerSecret }
func (d *writerDriver) Close()                { d.server.Close() }
func (d *writerDriver) serveHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.Contains(r.URL.String(), writerSecret) {
		panic("secret in URL")
	}
	switch d.provider {
	case "gitea":
		if r.Header.Get("Authorization") != "token "+writerSecret {
			panic("missing Gitea auth")
		}
	case "github":
		if r.Header.Get("Authorization") != "Bearer "+writerSecret {
			panic("missing GitHub auth")
		}
	case "gitlab":
		if r.Header.Get("PRIVATE-TOKEN") != writerSecret {
			panic("missing GitLab auth")
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if d.fail {
		http.Error(w, writerSecret, http.StatusForbidden)
		return
	}
	comment := strings.Contains(r.URL.Path, "/comments") || strings.Contains(r.URL.Path, "/notes")
	if r.Method == http.MethodGet {
		if comment {
			_ = json.NewEncoder(w).Encode(d.comments)
		} else {
			_ = json.NewEncoder(w).Encode(d.statuses)
		}
		return
	}
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		panic(err)
	}
	d.bodies = append(d.bodies, string(raw))
	if comment {
		var value struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(raw, &value)
		record := commentRecord{ID: int64(len(d.comments) + 1), Body: value.Body, UpdatedAt: "2026-01-01T00:00:00Z"}
		d.comments = append(d.comments, record)
		d.posts[integrationsdk.ForgeWriteComment]++
		_ = json.NewEncoder(w).Encode(record)
		return
	}
	var value struct {
		Context     string `json:"context"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(raw, &value)
	record := statusRecord{ID: int64(len(d.statuses) + 11), Context: value.Context, Name: value.Name, Description: value.Description, UpdatedAt: "2026-01-01T00:00:00Z"}
	d.statuses = append(d.statuses, record)
	d.posts[integrationsdk.ForgeWriteStatus]++
	_ = json.NewEncoder(w).Encode(record)
}

func TestProviderForgeWritersConformance(t *testing.T) {
	for _, provider := range []string{"gitea", "github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			conformance.RunForgeWriterSuite(t, func(t *testing.T) conformance.ForgeWriterDriver { return newWriterDriver(t, provider) })
		})
	}
}

func TestForgeWriterRejectsCrossOriginRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("cross-origin contacted") }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
	defer server.Close()
	writer, err := New("github", server.URL, writerSecret, "owner", "repo", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.Write(context.Background(), newWriterDriverPayload())
	if err == nil || strings.Contains(err.Error(), writerSecret) {
		t.Fatalf("err=%v", err)
	}
}

func TestForgeWriterFailureClassificationAndRedaction(t *testing.T) {
	for _, test := range []struct {
		status int
		class  string
	}{{http.StatusForbidden, "blocked_configuration"}, {http.StatusNotFound, "binding_failure"}} {
		t.Run(test.class, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, writerSecret, test.status)
			}))
			defer server.Close()
			writer, err := New("github", server.URL, writerSecret, "owner", "repo", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			_, err = writer.Write(context.Background(), newWriterDriverPayload())
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Class != test.class || strings.Contains(err.Error(), writerSecret) {
				t.Fatalf("err=%v", err)
			}
		})
	}
	t.Run("network", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		writer, err := New("github", server.URL, writerSecret, "owner", "repo", server.Client())
		if err != nil {
			t.Fatal(err)
		}
		server.Close()
		_, err = writer.Write(context.Background(), newWriterDriverPayload())
		if err == nil || !strings.Contains(err.Error(), "transport failed") || strings.Contains(err.Error(), writerSecret) {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestGitLabMarkerScanUsesKeysetPageHeader(t *testing.T) {
	write := newWriterDriverPayload()
	gets, posts := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			t.Fatal("marker scan should prevent post")
		}
		gets++
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("X-Next-Page", "cursor-2")
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode([]commentRecord{{ID: 17, Body: write.OriginMarker, UpdatedAt: "2026-01-01T00:00:00Z"}})
	}))
	defer server.Close()
	writer, err := New("gitlab", server.URL, writerSecret, "owner", "repo", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := writer.Write(context.Background(), write)
	if err != nil || receipt.ProviderID != "17" || gets != 2 || posts != 0 {
		t.Fatalf("receipt=%#v gets=%d posts=%d err=%v", receipt, gets, posts, err)
	}
}

func newWriterDriverPayload() integrationsdk.ForgeWrite {
	payload := integrationsdk.ForgeWritePayload{Kind: integrationsdk.ForgeWriteComment, TaskID: "MANIFEST-42", OperationID: strings.Repeat("a", 64), Number: 12}
	raw, _ := json.Marshal(payload)
	key := "magic:" + strings.Repeat("b", 64)
	return integrationsdk.ForgeWrite{IdempotencyKey: key, OriginMarker: integrationsdk.OriginMarker(key), Payload: raw}
}
