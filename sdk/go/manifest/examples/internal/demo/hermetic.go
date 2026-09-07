package demo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
)

// NewHermeticService returns a stand-in for manifest-api that answers with the
// shapes the real service answers with.
//
// It lives beside the examples rather than in a test file so all three example
// programs share one, and so each program's own test exercises the program
// itself rather than a copy of it. It performs no verification: this is a
// fixture for demonstrating the CLIENT, and the service's own tests are where
// its verification is proven.
func NewHermeticService() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		writer.Header().Set("Content-Type", "application/json")
		if request.Header.Get("Authorization") == "" {
			writer.WriteHeader(http.StatusUnauthorized)
			_, _ = writer.Write([]byte(`{"errors":[{"message":"an Authorization header is required","extensions":{"code":"UNAUTHENTICATED"}}]}`))
			return
		}
		var document struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(body, &document)
		switch {
		case strings.Contains(document.Query, "prepareMutation"):
			_, _ = writer.Write([]byte(`{"data":{"prepareMutation":{"preparationToken":"tok","unsignedEvent":{"kind":1900},"method":"m","expiresAt":1}}}`))
		case strings.Contains(document.Query, "search("):
			_, _ = writer.Write([]byte(`{"data":{"search":{"nextCursor":"","results":[]}}}`))
		case strings.Contains(document.Query, "comments("):
			_, _ = writer.Write([]byte(`{"data":{"comments":{"comments":[]}}}`))
		case strings.Contains(document.Query, "initiatives("):
			_, _ = writer.Write([]byte(`{"data":{"initiatives":{"projects":[]}}}`))
		case strings.Contains(document.Query, "projectHealth("):
			_, _ = writer.Write([]byte(`{"data":{"projectHealth":{"project":"p","updates":[]}}}`))
		case strings.Contains(document.Query, "projectRollup("):
			_, _ = writer.Write([]byte(`{"data":{"projectRollup":{"rollup":{"coordinate":"p","tasks":{"totalCount":0,"completedCount":0,"progressPpm":0}}}}}`))
		case strings.Contains(document.Query, "roadmap("):
			_, _ = writer.Write([]byte(`{"data":{"roadmap":{"repository":"r","entries":[]}}}`))
		case strings.Contains(document.Query, "notificationPreferences("):
			_, _ = writer.Write([]byte(`{"data":{"notificationPreferences":{"owner":"","found":false,"preferences":null}}}`))
		case strings.Contains(document.Query, "inbox("):
			_, _ = writer.Write([]byte(`{"data":{"inbox":{"owner":"","evaluatedAt":1,"complete":true,"nextCursor":"","entries":[]}}}`))
		case strings.Contains(document.Query, "projects("):
			_, _ = writer.Write([]byte(`{"data":{"projects":{"projects":[]}}}`))
		default:
			_, _ = writer.Write([]byte(`{"data":{"tasks":{"nextCursor":"","tasks":[]}}}`))
		}
	}))
}

// ExampleArgs builds the flags an example needs to reach a hermetic service.
func ExampleArgs(endpoint string, extra ...string) []string {
	return append([]string{
		"--endpoint", endpoint,
		"--repository", "30617:" + strings.Repeat("a", 64) + ":manifest",
		"--grant", strings.Repeat("3", 64),
	}, extra...)
}
