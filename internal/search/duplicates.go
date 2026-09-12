package search

import (
	"fmt"
	"math"
	"math/bits"
	"strings"
)

const (
	DuplicateScoringVersion = "lexical-duplicate-v1"
	DuplicateScoreMaxPPM    = int32(1_000_000)
)

type DuplicateClassification string

const (
	DuplicateExactTitle DuplicateClassification = "exact_title"
	DuplicateLexical    DuplicateClassification = "lexical"
)

type DuplicateSimilarity struct {
	ScorePPM       int32                   `json:"score_ppm"`
	Classification DuplicateClassification `json:"classification,omitempty"`
	SharedTerms    int                     `json:"shared_terms"`
	Eligible       bool                    `json:"eligible"`
}

// CompareDuplicateDocuments returns the frozen symmetric lexical duplicate
// score. Documents must contain every canonical search field exactly once.
func CompareDuplicateDocuments(left, right Document) (DuplicateSimilarity, error) {
	leftFields, err := duplicateDocumentFields(left)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("left duplicate document: %w", err)
	}
	rightFields, err := duplicateDocumentFields(right)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("right duplicate document: %w", err)
	}
	leftVector, leftTotal, err := duplicateWeightedVector(leftFields)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("left duplicate document: %w", err)
	}
	rightVector, rightTotal, err := duplicateWeightedVector(rightFields)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("right duplicate document: %w", err)
	}
	sharedTerms, overlap, err := duplicateOverlap(leftVector, rightVector)
	if err != nil {
		return DuplicateSimilarity{}, err
	}
	result := DuplicateSimilarity{SharedTerms: sharedTerms}
	leftTitle := leftFields[FieldTitle].Tokens
	rightTitle := rightFields[FieldTitle].Tokens
	leftRaw := strings.TrimSpace(leftFields[FieldTitle].Text)
	if len(leftTitle) != 0 && !isSentinelTitle(leftRaw) && equalTokenSequence(leftTitle, rightTitle) {
		result.ScorePPM = DuplicateScoreMaxPPM
		result.Classification = DuplicateExactTitle
		result.Eligible = true
		return result, nil
	}
	if len(leftVector) < 2 || len(rightVector) < 2 || sharedTerms < 2 {
		return result, nil
	}
	denominator, err := checkedAddInt64(leftTotal, rightTotal)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("duplicate score denominator: %w", err)
	}
	numerator, err := checkedAddInt64(overlap, overlap)
	if err != nil {
		return DuplicateSimilarity{}, fmt.Errorf("duplicate score numerator: %w", err)
	}
	score, err := duplicateRatioPPM(numerator, denominator)
	if err != nil {
		return DuplicateSimilarity{}, err
	}
	if score == 0 {
		return result, nil
	}
	result.ScorePPM = score
	result.Classification = DuplicateLexical
	result.Eligible = true
	return result, nil
}

func duplicateDocumentFields(document Document) (map[FieldName]Field, error) {
	fields := make(map[FieldName]Field, 5)
	for _, field := range document.Fields {
		if _, ok := fieldWeight(field.Name); !ok {
			return nil, fmt.Errorf("unknown field %q", field.Name)
		}
		if _, duplicate := fields[field.Name]; duplicate {
			return nil, fmt.Errorf("duplicate field %q", field.Name)
		}
		fields[field.Name] = field
	}
	for _, name := range []FieldName{FieldTitle, FieldDescription, FieldDesign, FieldNotes, FieldComments} {
		if _, ok := fields[name]; !ok {
			return nil, fmt.Errorf("missing field %q", name)
		}
	}
	return fields, nil
}

func duplicateWeightedVector(fields map[FieldName]Field) (map[string]int64, int64, error) {
	vector := make(map[string]int64)
	var total int64
	for _, name := range []FieldName{FieldTitle, FieldDescription, FieldDesign, FieldNotes, FieldComments} {
		field := fields[name]
		weight, _ := fieldWeight(name)
		for _, token := range field.Tokens {
			if token == "" {
				return nil, 0, fmt.Errorf("field %q contains an empty token", name)
			}
			value, err := checkedAddInt64(vector[token], weight)
			if err != nil {
				return nil, 0, fmt.Errorf("field %q token %q weight: %w", name, token, err)
			}
			vector[token] = value
			total, err = checkedAddInt64(total, weight)
			if err != nil {
				return nil, 0, fmt.Errorf("document weight: %w", err)
			}
		}
	}
	return vector, total, nil
}

func duplicateOverlap(left, right map[string]int64) (int, int64, error) {
	if len(left) > len(right) {
		left, right = right, left
	}
	shared := 0
	var overlap int64
	for token, leftWeight := range left {
		rightWeight, ok := right[token]
		if !ok {
			continue
		}
		shared++
		if rightWeight < leftWeight {
			leftWeight = rightWeight
		}
		var err error
		overlap, err = checkedAddInt64(overlap, leftWeight)
		if err != nil {
			return 0, 0, fmt.Errorf("duplicate overlap: %w", err)
		}
	}
	return shared, overlap, nil
}

func duplicateRatioPPM(numerator, denominator int64) (int32, error) {
	if numerator < 0 || denominator <= 0 || numerator > denominator {
		return 0, fmt.Errorf("invalid duplicate score ratio %d/%d", numerator, denominator)
	}
	hi, lo := bits.Mul64(uint64(numerator), uint64(DuplicateScoreMaxPPM))
	if hi >= uint64(denominator) {
		return 0, fmt.Errorf("duplicate score quotient overflow")
	}
	quotient, _ := bits.Div64(hi, lo, uint64(denominator))
	if quotient > uint64(DuplicateScoreMaxPPM) {
		return 0, fmt.Errorf("duplicate score exceeds ppm range")
	}
	return int32(quotient), nil
}

func checkedAddInt64(left, right int64) (int64, error) {
	if right > 0 && left > math.MaxInt64-right || right < 0 && left < math.MinInt64-right {
		return 0, fmt.Errorf("integer overflow")
	}
	return left + right, nil
}

func equalTokenSequence(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// isSentinelTitle mirrors sentinel.IsSentinelTitle. The search package is a
// stdlib-only purity fold, so it cannot import internal/sentinel directly.
// When a new sentinel is added to internal/sentinel it must be duplicated here.
func isSentinelTitle(s string) bool {
	return s == "[purged]"
}
