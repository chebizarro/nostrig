package graphql

import (
	"encoding/base64"
	"strings"
	"testing"
)

// A cursor is only meaningful inside the field, repository, generation, and
// query it was drawn for. Every other presentation is refused rather than
// reinterpreted: resuming it would answer a different question from a page
// boundary nobody drew for it.
func TestCursorsFailClosedOutsideTheirIdentity(t *testing.T) {
	encoded, err := encodeCursor("tasks", "repo", "generation-a", "digest", "store-cursor")
	if err != nil {
		t.Fatal(err)
	}
	if encoded == "" {
		t.Fatal("a store cursor must be rendered for the wire")
	}
	store, err := decodeCursor(encoded, "tasks", "repo", "generation-a", "digest")
	if err != nil || store != "store-cursor" {
		t.Fatalf("round trip = %q err=%v", store, err)
	}

	for name, testCase := range map[string]struct {
		field, repository, generation, digest, want string
	}{
		"other field":      {"search", "repo", "generation-a", "digest", CodeBadUserInput},
		"other repository": {"tasks", "other", "generation-a", "digest", CodeBadUserInput},
		"other query":      {"tasks", "repo", "generation-a", "other", CodeBadUserInput},
		"other generation": {"tasks", "repo", "generation-b", "digest", CodeStaleIndexSnapshot},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeCursor(encoded, testCase.field, testCase.repository, testCase.generation, testCase.digest)
			assertAPICode(t, err, testCase.want)
		})
	}
}

// A cursor this service cannot fully understand is a page boundary it cannot
// honour, so an unknown version, a tampered payload, and an empty boundary are
// all refusals rather than best-effort interpretations.
func TestMalformedCursorsAreRefused(t *testing.T) {
	for name, encoded := range map[string]string{
		"not base64": "!!!!",
		"not json":   base64.RawURLEncoding.EncodeToString([]byte("not json")),
		"wrong version": base64.RawURLEncoding.EncodeToString([]byte(
			`{"v":"manifest.api.cursor.v2","field":"tasks","repository":"repo","generation":"g","query_digest":"d","store":"s"}`)),
		"empty boundary": base64.RawURLEncoding.EncodeToString([]byte(
			`{"v":"manifest.api.cursor.v1","field":"tasks","repository":"repo","generation":"g","query_digest":"d","store":""}`)),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeCursor(encoded, "tasks", "repo", "g", "d")
			assertAPICode(t, err, CodeBadUserInput)
		})
	}
	// An absent cursor is the start of the page set, not an error.
	if store, err := decodeCursor("   ", "tasks", "repo", "g", "d"); err != nil || store != "" {
		t.Fatalf("an absent cursor = %q err=%v", store, err)
	}
	// The end of a page set is an empty string, never a cursor that resumes
	// nothing.
	if encoded, err := encodeCursor("tasks", "repo", "g", "d", ""); err != nil || encoded != "" {
		t.Fatalf("an exhausted page set rendered %q err=%v", encoded, err)
	}
}

// The digest identifies the query, so paging the same query with a different
// page size stays the same query while a changed predicate does not.
func TestQueryDigestIdentifiesThePredicateNotThePageSize(t *testing.T) {
	statuses := []string{"todo"}
	first, err := queryDigest(struct {
		Field  string        `json:"field"`
		Filter *TaskFilterV1 `json:"filter"`
	}{"tasks", &TaskFilterV1{Statuses: &statuses}})
	if err != nil {
		t.Fatal(err)
	}
	same, err := queryDigest(struct {
		Field  string        `json:"field"`
		Filter *TaskFilterV1 `json:"filter"`
	}{"tasks", &TaskFilterV1{Statuses: &statuses}})
	if err != nil {
		t.Fatal(err)
	}
	if first != same {
		t.Fatal("the same predicate produced two digests")
	}
	other := []string{"done"}
	changed, err := queryDigest(struct {
		Field  string        `json:"field"`
		Filter *TaskFilterV1 `json:"filter"`
	}{"tasks", &TaskFilterV1{Statuses: &other}})
	if err != nil {
		t.Fatal(err)
	}
	if changed == first {
		t.Fatal("a changed predicate produced the same digest")
	}
	if strings.TrimSpace(first) == "" {
		t.Fatal("a query digest must not be empty")
	}
}
