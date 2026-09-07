package importinterchange

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/beads"
	githubapi "github.com/chebizarro/nostrig/internal/github"
	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func snapshotMapping() Mapping {
	return Mapping{Schema: MappingSchema, States: map[string]string{"open": "open", "closed": "closed", "completed": "closed"}, Priorities: map[string]int32{}, Principals: map[string]Principal{}}
}

func TestGitHubSnapshotPaginationMapsIssuesMilestonesLabelsCommentsAndAliases(t *testing.T) {
	requests, unconfiguredRequests := 0, 0
	unconfigured := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { unconfiguredRequests++ }))
	defer unconfigured.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/widgets/issues" && r.URL.Query().Get("page") == "1":
			w.Header().Set("Link", "<"+unconfigured.URL+`/repos/acme/widgets/issues?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"number":123,"title":"Parent","body":"body gh-secret","state":"open","labels":[{"name":"bug"}],"milestone":{"number":7,"title":"M1","description":"milestone"},"assignee":{"login":"alice"},"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}]`))
		case r.URL.Path == "/repos/acme/widgets/issues" && r.URL.Query().Get("page") == "2":
			_, _ = w.Write([]byte(`[{"number":124,"title":"Done","state":"closed","labels":[{"name":"release"}],"created_at":"2026-01-03T00:00:00Z","updated_at":"2026-01-04T00:00:00Z"},{"number":99,"title":"PR","pull_request":{"url":"ignored"}}]`))
		case r.URL.Path == "/repos/acme/widgets/issues/123/comments" && r.URL.Query().Get("page") == "1":
			w.Header().Set("Link", "<"+unconfigured.URL+`/repos/acme/widgets/issues/123/comments?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":501,"body":"first gh-secret comment","user":{"login":"bob"},"created_at":"2026-01-05T00:00:00Z"}]`))
		case r.URL.Path == "/repos/acme/widgets/issues/123/comments" && r.URL.Query().Get("page") == "2":
			_, _ = w.Write([]byte(`[{"id":502,"body":"second comment","user":{"login":"carol"},"created_at":"2026-01-06T00:00:00Z"}]`))
		case r.URL.Path == "/repos/acme/widgets/issues/124/comments":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Fatalf("unexpected GitHub request %s", r.URL.String())
		}
	}))
	defer server.Close()
	client, err := githubapi.NewClient(server.URL, "gh-secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	result, err := FetchGitHubSnapshot(context.Background(), client, "acme", "widgets", "all", snapshotMapping())
	if err != nil {
		t.Fatal(err)
	}
	if requests != 5 || unconfiguredRequests != 0 || len(result.Document.Tasks) != 2 || result.Document.Tasks[0].OriginalID != "acme/widgets#123" {
		t.Fatalf("requests=%d unconfigured=%d document=%+v", requests, unconfiguredRequests, result.Document)
	}
	first := result.Document.Tasks[0]
	if first.Project != "github:acme/widgets:milestone:7" || len(first.Labels) != 1 || first.Labels[0] != "bug" || len(first.Comments) != 2 || strings.Contains(first.Description+first.Comments[0].Body, "gh-secret") {
		t.Fatalf("first=%+v", first)
	}
	prepared, plan := planVendor(t, result, snapshotMapping())
	if !plan.Executable || len(plan.Tasks) != 2 || len(plan.Comments) != 2 || prepared.Exact.Aliases[0].OriginalID != "acme/widgets#123" {
		t.Fatalf("plan=%+v exact=%+v", plan, prepared.Exact)
	}
	for _, comment := range plan.Comments {
		if comment.Payload.Mode != protocol.CommentModeNote || comment.Payload.AssertedAuthor == "" || comment.Payload.AssertedCreatedAt == nil {
			t.Fatalf("comment=%+v", comment)
		}
	}
}

func TestGitLabSnapshotPaginationMapsIssuesMilestonesLabelsNotesAndAliases(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.EscapedPath()
		switch {
		case strings.HasSuffix(path, "/issues") && r.URL.Query().Get("page") == "":
			w.Header().Set("X-Next-Page", "2")
			_, _ = w.Write([]byte(`[{"iid":41,"title":"Open","description":"body gl-secret","state":"opened","labels":["bug"],"milestone":{"iid":3,"title":"M1","description":"milestone"},"assignee":{"username":"alice","name":"Alice"},"created_at":"2026-02-01T00:00:00Z","updated_at":"2026-02-02T00:00:00Z"}]`))
		case strings.HasSuffix(path, "/issues") && r.URL.Query().Get("page") == "2":
			_, _ = w.Write([]byte(`[{"iid":42,"title":"Closed","state":"closed","labels":["release"],"created_at":"2026-02-03T00:00:00Z","updated_at":"2026-02-04T00:00:00Z"}]`))
		case strings.HasSuffix(path, "/issues/41/notes") && r.URL.Query().Get("page") == "":
			w.Header().Set("X-Next-Page", "2")
			_, _ = w.Write([]byte(`[{"id":701,"body":"first gl-secret note","author":{"username":"bob","name":"Bob"},"created_at":"2026-02-05T00:00:00Z"},{"id":700,"body":"system","system":true}]`))
		case strings.HasSuffix(path, "/issues/41/notes") && r.URL.Query().Get("page") == "2":
			_, _ = w.Write([]byte(`[{"id":702,"body":"second note","author":{"username":"carol","name":"Carol"},"created_at":"2026-02-06T00:00:00Z"}]`))
		case strings.HasSuffix(path, "/issues/42/notes"):
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Fatalf("unexpected GitLab request %s", r.URL.String())
		}
	}))
	defer server.Close()
	client, err := gitlabapi.NewClient(server.URL, "gl-secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	mapping := snapshotMapping()
	mapping.States["opened"] = "open"
	result, err := FetchGitLabSnapshot(context.Background(), client, "group/widgets", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 5 || len(result.Document.Tasks) != 2 || result.Document.Tasks[0].OriginalID != "group/widgets#41" {
		t.Fatalf("requests=%d document=%+v", requests, result.Document)
	}
	first := result.Document.Tasks[0]
	if first.Project != "gitlab:group/widgets:milestone:3" || len(first.Comments) != 2 || first.Labels[0] != "bug" || strings.Contains(first.Description+first.Comments[0].Body, "gl-secret") {
		t.Fatalf("first=%+v", first)
	}
	prepared, plan := planVendor(t, result, mapping)
	if !plan.Executable || len(plan.Tasks) != 2 || len(plan.Comments) != 2 || prepared.Exact.Aliases[0].OriginalID != "group/widgets#41" {
		t.Fatalf("plan=%+v exact=%+v", plan, prepared.Exact)
	}
}

func TestAsanaJSONFixtureMapsParentProjectLabelsAndCommentNotes(t *testing.T) {
	file, err := os.Open("testdata/vendors/asana.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	mapping := snapshotMapping()
	result, err := DecodeAsanaJSON(file, "asana.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Document.Tasks) != 2 || result.Document.Tasks[1].Parent != "task-1" || result.Document.Tasks[0].Project != "project-1" {
		t.Fatalf("document=%+v", result.Document)
	}
	_, plan := planVendor(t, result, mapping)
	if !plan.Executable || len(plan.Comments) != 1 || plan.Comments[0].Payload.Mode != protocol.CommentModeNote || plan.Comments[0].Payload.AssertedAuthor != "Alice Example" {
		t.Fatalf("plan=%+v", plan)
	}
}

func TestAsanaJSONAcceptsGzippedResourceExport(t *testing.T) {
	raw, err := os.ReadFile("testdata/vendors/asana.json")
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := DecodeAsanaJSON(bytes.NewReader(compressed.Bytes()), "asana.json.gz", snapshotMapping())
	if err != nil || len(result.Document.Tasks) != 2 {
		t.Fatalf("tasks=%d err=%v", len(result.Document.Tasks), err)
	}
}

// TestShortcutIsNoLongerDeferred replaces the skeleton's fails-if-improved
// assertion, which was a tripwire: it pinned the refusal wording so that
// implementing the format could not land without the acceptance ledger being
// updated in the same change. The format landed, so the tripwire is spent and
// this is what stands in its place -- an empty export is now a valid empty
// document rather than a refusal naming a follow-up.
func TestShortcutIsNoLongerDeferred(t *testing.T) {
	result, err := DecodeShortcutJSON(strings.NewReader(`{}`), "shortcut.json", snapshotMapping())
	if err != nil {
		t.Fatalf("an empty Shortcut export is empty, not an error: %v", err)
	}
	if result.Document.Source != ShortcutSource {
		t.Fatalf("document=%+v", result.Document)
	}
	if len(result.Document.Tasks) != 0 || len(result.Document.Projects) != 0 || len(result.Document.Cycles) != 0 {
		t.Fatalf("an empty export must produce empty catalogs: %+v", result.Document)
	}
	if _, err := DecodeVendor("shortcut-json", strings.NewReader(`{}`), "shortcut.json", snapshotMapping()); err != nil {
		t.Fatalf("shortcut-json is not reachable through the shared dispatch: %v", err)
	}
}

func TestAsanaUnmappedStatesRefuseAsCanonicalSet(t *testing.T) {
	file, err := os.Open("testdata/vendors/asana.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	mapping := snapshotMapping()
	mapping.States = map[string]string{}
	result, err := DecodeAsanaJSON(file, "asana.json", mapping)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(context.Background(), result.Document, mapping, "asana.json", beads.DefaultInterchangeLimits()); err == nil || err.Error() != "unmapped states: completed, open" {
		t.Fatalf("err=%v", err)
	}
}
