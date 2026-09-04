package graphql

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every bound is a promise about what one request may cost this service. A
// bound that clamps instead of refusing is a caller believing it received
// everything it asked for.
func TestPageBoundsRefuseRatherThanClamp(t *testing.T) {
	f := newFixture(t, false)
	for _, testCase := range []struct{ name, document string }{
		{"tasks", fmt.Sprintf(`{ tasks(repository:%q, limit:501) { nextCursor } }`, f.repository)},
		{"search", fmt.Sprintf(`{ search(repository:%q, text:"a", limit:501) { nextCursor } }`, f.repository)},
		{"history", fmt.Sprintf(`{ taskHistory(repository:%q, task:"task-1", limit:201) { nextCursor } }`, f.repository)},
		{"graph depth", fmt.Sprintf(`{ taskGraph(repository:%q, task:"task-1", maxDepth:17) { nextCursor } }`, f.repository)},
		{"bounded list", fmt.Sprintf(`{ views(repository:%q, limit:201) { views { id } } }`, f.repository)},
		{"zero page", fmt.Sprintf(`{ tasks(repository:%q, limit:0) { nextCursor } }`, f.repository)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			codes := f.execErrors(t, testCase.document, nil)
			if len(codes) != 1 || codes[0] != CodeBadUserInput {
				t.Fatalf("bound was not enforced: %v", codes)
			}
		})
	}
}

// The cost budget bounds a document that fans out across many root fields, not
// only one that asks a single field for a large page.
func TestQueryCostBudgetRefusesTheWholeResponse(t *testing.T) {
	f := newFixture(t, false)
	server, err := NewServer(Dependencies{
		Store: f.store, Reads: f.server.deps.Reads, MethodAuthorizer: f.authorizer,
		Now: f.server.deps.Now,
	}, Config{CostBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	codes := f.execErrors(t, fmt.Sprintf(
		`{ a: tasks(repository:%q, limit:100) { nextCursor } b: tasks(repository:%q, limit:100) { nextCursor } }`,
		f.repository, f.repository), nil)
	found := false
	for _, code := range codes {
		if code == CodeQueryCostExceeded {
			found = true
		}
	}
	if !found {
		t.Fatalf("the cost budget did not refuse an over-budget document: %v", codes)
	}
}

// A configuration that widens a documented bound is refused at construction.
// A server that silently accepted it would be serving a different contract from
// the one it publishes.
func TestConfigurationCannotWidenTheDocumentedBounds(t *testing.T) {
	for name, config := range map[string]Config{
		"body":     {MaxBodyBytes: DefaultMaxBodyBytes * 2},
		"document": {MaxDocumentBytes: DefaultMaxDocumentBytes * 2},
		"depth":    {MaxDepth: DefaultMaxDepth + 1},
		"cost":     {CostBudget: DefaultCostBudget + 1},
	} {
		if _, err := NewServer(Dependencies{}, config); err == nil {
			t.Errorf("a configuration widening the %s bound was accepted", name)
		}
	}
}

// Malformed input never reaches a store.
func TestMalformedRequestsAreRefusedBeforeAnyRead(t *testing.T) {
	f := newFixture(t, false)
	for name, document := range map[string]string{
		"unparseable":   `{ tasks(repository: }`,
		"unknown field": fmt.Sprintf(`{ nosuchfield(repository:%q) { id } }`, f.repository),
		"empty":         `   `,
	} {
		t.Run(name, func(t *testing.T) {
			if codes := f.execErrors(t, document, nil); len(codes) == 0 {
				t.Fatal("a malformed document was accepted")
			}
		})
	}
	// A variable of the wrong type is refused by validation rather than packed.
	codes := f.execErrors(t, `query($limit: Int) { tasks(repository:"r", limit:$limit) { nextCursor } }`,
		map[string]any{"limit": "not-a-number"})
	if len(codes) == 0 {
		t.Fatal("a mistyped variable was accepted")
	}
}

// Selection depth is bounded so a recursive document cannot make one request
// walk the schema indefinitely.
func TestSelectionDepthIsBounded(t *testing.T) {
	f := newFixture(t, false)
	document := fmt.Sprintf(`{ task(repository:%q, task:"task-1") { %s } }`,
		f.repository, strings.Repeat("task { ", 14)+"task { id }"+strings.Repeat(" }", 14))
	if codes := f.execErrors(t, document, nil); len(codes) == 0 {
		t.Fatal("an over-deep document was accepted")
	}
}

// The transport accepts one JSON operation over POST and nothing else.
func TestHTTPTransportBounds(t *testing.T) {
	f := newFixture(t, false)
	handler := f.server.Handler()

	// Every transport bound below is enforced before authentication, because a
	// malformed or oversized request must be refused without this service
	// having to verify a signature over it first.
	get := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, get)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", recorder.Code)
	}

	batch := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`[{"query":"{ __typename }"}]`))
	batch.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, batch)
	assertCode(t, recorder.Body.Bytes(), CodeBadUserInput)

	form := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`query={ __typename }`))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, form)
	if recorder.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form status = %d, want 415", recorder.Code)
	}

	oversize := httptest.NewRequest(http.MethodPost, "/graphql",
		strings.NewReader(`{"query":"`+strings.Repeat("#", int(DefaultMaxBodyBytes)+16)+`"}`))
	oversize.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, oversize)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status = %d, want 413", recorder.Code)
	}

	body, err := json.Marshal(Request{Query: fmt.Sprintf(`{ tasks(repository:%q) { tasks { id } } }`, f.repository)})
	if err != nil {
		t.Fatal(err)
	}

	// A well-formed request with no credential is refused: there is no
	// anonymous read path.
	anonymous := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body)))
	anonymous.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, anonymous)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("an unauthenticated request returned %d, want 401", recorder.Code)
	}

	ok := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body)))
	ok.Header.Set("Content-Type", "application/json")
	ok.Header.Set("Authorization", f.signAuthEvent(t, fixtureReaderKey, http.MethodPost, "/graphql", body))
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, ok)
	if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), `"errors"`) {
		t.Fatalf("a well-formed authenticated request failed: %d %s", recorder.Code, recorder.Body.String())
	}
}

func assertCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var response struct {
		Errors []struct {
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Errors) == 0 {
		t.Fatalf("expected a refusal, got %s", body)
	}
	if code, _ := response.Errors[0].Extensions["code"].(string); code != want {
		t.Fatalf("code = %q, want %q (%s)", code, want, body)
	}
}

// The schema declares each field's default page size and the Go constants
// document it. Two statements of one number drift, so the drift is asserted
// away: a default changed in one place and not the other is a contract that
// says two different things.
func TestSchemaDefaultsMatchTheDocumentedPageSizes(t *testing.T) {
	source := SchemaSource()
	for _, expectation := range []struct {
		field, declaration string
	}{
		{"tasks", fmt.Sprintf("tasks(repository: String!, filter: TaskFilterV1, limit: Int = %d", DefaultTaskPageSize)},
		{"search", fmt.Sprintf("filter: TaskFilterV1, limit: Int = %d", DefaultSearchPageSize)},
		{"taskHistory", fmt.Sprintf("taskHistory(repository: String!, task: String!, limit: Int = %d", DefaultHistoryPageSize)},
		{"taskGraph", fmt.Sprintf("maxDepth: Int = 4, limit: Int = %d", DefaultGraphPageSize)},
		{"projects", fmt.Sprintf("includeArchived: Boolean = false, limit: Int = %d", DefaultBoundedListSize)},
		{"cycles", fmt.Sprintf("includeClosed: Boolean = false, limit: Int = %d", DefaultBoundedListSize)},
		{"views", fmt.Sprintf("includeDeleted: Boolean = false, limit: Int = %d", DefaultBoundedListSize)},
		{"intakes", fmt.Sprintf("linkedTask: String = \"\", limit: Int = %d", DefaultBoundedListSize)},
	} {
		if !strings.Contains(source, expectation.declaration) {
			t.Errorf("%s: the schema does not declare %q", expectation.field, expectation.declaration)
		}
	}
}
