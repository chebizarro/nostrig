package intake

import (
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

func suggestionRequest(t *testing.T, title, body string) protocol.IntakeRequestV1 {
	t.Helper()
	s := newScenario(t)
	request := s.request
	request.IntakeID, request.Title, request.Body = "", title, body
	canonical, err := protocol.CanonicalIntakeRequestV1(request)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func suggestionTask(t *testing.T, taskID, title, description, design, notes string, comments ...string) DuplicateCandidate {
	t.Helper()
	document, err := search.Build(title, description, design, notes, comments)
	if err != nil {
		t.Fatal(err)
	}
	return DuplicateCandidate{TaskID: taskID, Document: document}
}

// The adapter is the whole of the intake side, so what it does and does not
// fill is worth asserting rather than assuming. A design, notes, or comments
// field that ever acquired content would silently change every score.
func TestDuplicateRequestDocumentMapsOnlyTitleAndBody(t *testing.T) {
	request := suggestionRequest(t, "Docs build fails", "on a clean checkout")
	request.Form.Fields = []protocol.IntakeFormFieldV1{{Key: "severity", Value: "urgent regression"}}
	document, err := DuplicateRequestDocument(request)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]search.FieldName, 0, len(document.Fields))
	for _, field := range document.Fields {
		names = append(names, field.Name)
	}
	want := []search.FieldName{search.FieldTitle, search.FieldDescription, search.FieldDesign, search.FieldNotes, search.FieldComments}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("field order=%v want %v", names, want)
	}
	for _, field := range document.Fields {
		switch field.Name {
		case search.FieldTitle:
			if !reflect.DeepEqual(field.Tokens, []string{"docs", "build", "fails"}) {
				t.Fatalf("title tokens=%v", field.Tokens)
			}
		case search.FieldDescription:
			if !reflect.DeepEqual(field.Tokens, []string{"on", "a", "clean", "checkout"}) {
				t.Fatalf("description tokens=%v", field.Tokens)
			}
		default:
			if len(field.Tokens) != 0 {
				t.Fatalf("%s carries %v; an intake request has no such field", field.Name, field.Tokens)
			}
		}
	}
	// The stated mismatch, asserted: form answers are not folded in. If that
	// changes, it changes every score, and it must be a decision rather than a
	// drift.
	for _, term := range document.UniqueTerms {
		if term == "urgent" || term == "regression" {
			t.Fatalf("form answers leaked into the duplicate document: %v", document.UniqueTerms)
		}
	}
}

func TestSuggestDuplicatesClassifiesThresholdsOrdersAndBounds(t *testing.T) {
	request := suggestionRequest(t, "docs build fails", "clean checkout")
	candidates := []DuplicateCandidate{
		suggestionTask(t, "t-exact", "Docs Build Fails", "", "", ""),
		suggestionTask(t, "t-lexical", "docs build fails badly", "clean checkout", "", ""),
		suggestionTask(t, "t-weak", "docs build", "", "", ""),
		suggestionTask(t, "t-unrelated", "completely different subject matter", "docs", "", ""),
	}

	strict, err := SuggestDuplicates(request, candidates, DuplicateSuggestionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(strict) != 2 {
		t.Fatalf("default threshold returned %#v", strict)
	}
	if strict[0].TaskID != "t-exact" || strict[0].ScorePPM != search.DuplicateScoreMaxPPM || strict[0].Classification != search.DuplicateExactTitle {
		t.Fatalf("first suggestion=%#v", strict[0])
	}
	if strict[1].TaskID != "t-lexical" || strict[1].Classification != search.DuplicateLexical || strict[1].ScorePPM >= search.DuplicateScoreMaxPPM {
		t.Fatalf("second suggestion=%#v", strict[1])
	}

	// The default is a THRESHOLD choice, not an eligibility one: t-weak scores a
	// real, eligible similarity and is withheld anyway. Lowering the bar shows
	// it, which is what proves the silence is deliberate rather than accidental.
	loose, err := SuggestDuplicates(request, candidates, DuplicateSuggestionOptions{ThresholdPPM: 500_000})
	if err != nil {
		t.Fatal(err)
	}
	if len(loose) != 3 || loose[2].TaskID != "t-weak" {
		t.Fatalf("loose threshold returned %#v", loose)
	}
	for _, suggestion := range loose {
		if suggestion.TaskID == "t-unrelated" {
			t.Fatal("a task sharing one common word is not a duplicate at any threshold this surface offers")
		}
	}

	bounded, err := SuggestDuplicates(request, candidates, DuplicateSuggestionOptions{ThresholdPPM: 500_000, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) != 1 || bounded[0].TaskID != "t-exact" {
		t.Fatalf("bounded=%#v", bounded)
	}
}

// Two candidates that score identically must order by identity, and the answer
// must not depend on which order the corpus happened to arrive in.
func TestSuggestDuplicatesIsDeterministicUnderCandidatePermutation(t *testing.T) {
	request := suggestionRequest(t, "docs build fails", "clean checkout")
	candidates := []DuplicateCandidate{
		suggestionTask(t, "t-b", "docs build fails badly", "clean checkout", "", ""),
		suggestionTask(t, "t-a", "docs build fails badly", "clean checkout", "", ""),
		suggestionTask(t, "t-c", "Docs Build Fails", "", "", ""),
	}
	forward, err := SuggestDuplicates(request, candidates, DuplicateSuggestionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(forward) != 3 || forward[0].TaskID != "t-c" || forward[1].TaskID != "t-a" || forward[2].TaskID != "t-b" {
		t.Fatalf("order=%#v", forward)
	}
	reversed := append([]DuplicateCandidate(nil), candidates...)
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}
	permuted, err := SuggestDuplicates(request, reversed, DuplicateSuggestionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(forward, permuted) {
		t.Fatalf("arrival order changed the hint: %#v vs %#v", forward, permuted)
	}
}

func TestSuggestDuplicatesRefusesUnusableInput(t *testing.T) {
	request := suggestionRequest(t, "docs build fails", "clean checkout")
	repeated := []DuplicateCandidate{
		suggestionTask(t, "t-a", "docs build fails", "", "", ""),
		suggestionTask(t, "t-a", "docs build fails", "", "", ""),
	}
	if _, err := SuggestDuplicates(request, repeated, DuplicateSuggestionOptions{}); err == nil {
		t.Fatal("the same task offered twice must be refused rather than ranked twice")
	}
	if _, err := SuggestDuplicates(request, []DuplicateCandidate{{TaskID: ""}}, DuplicateSuggestionOptions{}); err == nil {
		t.Fatal("a candidate without an identity must be refused")
	}
	// A partial document is not scoreable, and the scorer says so rather than
	// treating a missing field as empty.
	partial := []DuplicateCandidate{{TaskID: "t-a", Document: search.Document{Fields: []search.Field{{Name: search.FieldTitle}}}}}
	if _, err := SuggestDuplicates(request, partial, DuplicateSuggestionOptions{}); err == nil {
		t.Fatal("a document missing canonical fields must be refused")
	}
	for _, options := range []DuplicateSuggestionOptions{
		{ThresholdPPM: -1}, {ThresholdPPM: search.DuplicateScoreMaxPPM + 1},
		{Limit: -1}, {Limit: MaxDuplicateSuggestionLimit + 1},
	} {
		if _, err := SuggestDuplicates(request, nil, options); err == nil {
			t.Fatalf("options %#v must be refused", options)
		}
	}
	bounds, err := DuplicateSuggestionOptions{}.Normalized()
	if err != nil || bounds.ThresholdPPM != DefaultDuplicateSuggestionThresholdPPM || bounds.Limit != DefaultDuplicateSuggestionLimit {
		t.Fatalf("defaults=%#v err=%v", bounds, err)
	}
	// The default errs toward silence: it is stricter than the task-to-task
	// default, and this pins that relationship rather than the number alone.
	if DefaultDuplicateSuggestionThresholdPPM <= 500_000 {
		t.Fatalf("the intake suggestion threshold %d is no stricter than the task-to-task default", DefaultDuplicateSuggestionThresholdPPM)
	}
}
