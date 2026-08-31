package search

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeScoreAndSnippetDeterministic(t *testing.T) {
	document, err := Build("Résumé Search search", "Search details", "design", "notes", []string{"comment search", "note"})
	if err != nil {
		t.Fatal(err)
	}
	terms, err := NormalizeQuery("SEARCH résumé search")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(terms, []string{"résumé", "search"}) {
		t.Fatalf("terms = %#v", terms)
	}
	if !ContainsAll(document, terms) {
		t.Fatal("document did not contain literal terms")
	}
	score, matched := Score(document, terms)
	// title: 3 matches * 8, description: 1 * 4, comments: 1 * 1.
	if score != 29 || !reflect.DeepEqual(matched, []FieldName{FieldTitle, FieldDescription, FieldComments}) {
		t.Fatalf("score/matched = %d/%#v", score, matched)
	}
	if snippet := Snippet(document, matched); snippet != "Résumé Search search" {
		t.Fatalf("snippet = %q", snippet)
	}
	if len(document.HashedTerms) != len(document.UniqueTerms) || !strings.HasPrefix(document.HashedStream, " ") || !strings.HasSuffix(document.HashedStream, " ") {
		t.Fatalf("hashed document = %#v", document)
	}
}

func TestNormalizeRejectsInvalidUTF8AndClipsRunes(t *testing.T) {
	if _, err := NormalizeQuery(string([]byte{0xff})); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	text := strings.Repeat("界", MaxSnippetRunes+10)
	document, err := Build(text, "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(Snippet(document, []FieldName{FieldTitle}))); got != MaxSnippetRunes {
		t.Fatalf("snippet runes = %d", got)
	}
}
