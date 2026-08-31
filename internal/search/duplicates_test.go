package search

import (
	"math"
	"reflect"
	"testing"
)

func TestCompareDuplicateDocumentsExactTitleIsNormalizedAndSymmetric(t *testing.T) {
	left := duplicateTestDocument(t, "Résumé: Fix-It!", "leftonly", "", "", nil)
	right := duplicateTestDocument(t, "RÉSUMÉ fix it", "rightonly", "", "", nil)
	assertDuplicateSimilarity(t, left, right, DuplicateSimilarity{
		ScorePPM: DuplicateScoreMaxPPM, Classification: DuplicateExactTitle, SharedTerms: 3, Eligible: true,
	})

	one := duplicateTestDocument(t, "Alpha", "", "", "", nil)
	assertDuplicateSimilarity(t, one, one, DuplicateSimilarity{
		ScorePPM: DuplicateScoreMaxPPM, Classification: DuplicateExactTitle, SharedTerms: 1, Eligible: true,
	})
}

func TestCompareDuplicateDocumentsLexicalWeightingAndRounding(t *testing.T) {
	tests := []struct {
		name     string
		left     Document
		right    Document
		score    int32
		shared   int
		eligible bool
	}{
		{
			name:  "field weights",
			left:  duplicateTestDocument(t, "alpha beta", "", "", "", nil),
			right: duplicateTestDocument(t, "alpha", "beta", "", "", nil),
			score: 857142, shared: 2, eligible: true,
		},
		{
			name:  "repeated terms",
			left:  duplicateTestDocument(t, "alpha alpha beta", "", "", "", nil),
			right: duplicateTestDocument(t, "alpha beta beta", "", "", "", nil),
			score: 666666, shared: 2, eligible: true,
		},
		{
			name:  "comment contribution",
			left:  duplicateTestDocument(t, "alpha gamma", "", "", "", []string{"beta"}),
			right: duplicateTestDocument(t, "alpha delta", "", "", "", []string{"beta"}),
			score: 529411, shared: 2, eligible: true,
		},
		{
			name:   "one shared term",
			left:   duplicateTestDocument(t, "alpha beta", "", "", "", nil),
			right:  duplicateTestDocument(t, "alpha gamma", "", "", "", nil),
			shared: 1,
		},
		{
			name:  "short documents",
			left:  duplicateTestDocument(t, "alpha", "", "", "", nil),
			right: duplicateTestDocument(t, "beta", "", "", "", nil),
		},
		{
			name:  "unicode",
			left:  duplicateTestDocument(t, "Résumé Café", "", "", "", nil),
			right: duplicateTestDocument(t, "café résumé", "", "", "", nil),
			score: DuplicateScoreMaxPPM, shared: 2, eligible: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			want := DuplicateSimilarity{ScorePPM: test.score, SharedTerms: test.shared, Eligible: test.eligible}
			if test.eligible {
				want.Classification = DuplicateLexical
			}
			assertDuplicateSimilarity(t, test.left, test.right, want)
		})
	}
}

func TestCompareDuplicateDocumentsRejectsMalformedFields(t *testing.T) {
	valid := duplicateTestDocument(t, "alpha beta", "", "", "", nil)
	missing := valid
	missing.Fields = missing.Fields[:len(missing.Fields)-1]
	if _, err := CompareDuplicateDocuments(missing, valid); err == nil {
		t.Fatal("missing canonical field accepted")
	}
	duplicate := valid
	duplicate.Fields = append(append([]Field(nil), valid.Fields...), valid.Fields[0])
	if _, err := CompareDuplicateDocuments(valid, duplicate); err == nil {
		t.Fatal("duplicate canonical field accepted")
	}
}

func TestDuplicateCheckedArithmetic(t *testing.T) {
	if _, err := checkedAddInt64(math.MaxInt64, 1); err == nil {
		t.Fatal("positive overflow accepted")
	}
	if _, err := checkedAddInt64(math.MinInt64, -1); err == nil {
		t.Fatal("negative overflow accepted")
	}
	if score, err := duplicateRatioPPM(math.MaxInt64-1, math.MaxInt64); err != nil || score != 999999 {
		t.Fatalf("large exact ratio score=%d err=%v", score, err)
	}
}

func duplicateTestDocument(t *testing.T, title, description, design, notes string, comments []string) Document {
	t.Helper()
	document, err := Build(title, description, design, notes, comments)
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func assertDuplicateSimilarity(t *testing.T, left, right Document, want DuplicateSimilarity) {
	t.Helper()
	forward, err := CompareDuplicateDocuments(left, right)
	if err != nil {
		t.Fatal(err)
	}
	reverse, err := CompareDuplicateDocuments(right, left)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(forward, reverse) {
		t.Fatalf("asymmetric score: forward=%#v reverse=%#v", forward, reverse)
	}
	if !reflect.DeepEqual(forward, want) {
		t.Fatalf("similarity=%#v want=%#v", forward, want)
	}
}
