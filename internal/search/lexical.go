// Package search owns deterministic lexical tokenization and scoring. SQLite
// FTS, when available, is only a candidate accelerator and never defines
// matching, ranking, snippets, or ordering.
package search

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxSnippetRunes = 160

	fieldWeightTitle       int64 = 8
	fieldWeightDescription int64 = 4
	fieldWeightDesign      int64 = 3
	fieldWeightNotes       int64 = 2
	fieldWeightComments    int64 = 1
)

type FieldName string

const (
	FieldTitle       FieldName = "title"
	FieldDescription FieldName = "description"
	FieldDesign      FieldName = "design"
	FieldNotes       FieldName = "notes"
	FieldComments    FieldName = "comments"
)

type Field struct {
	Name   FieldName `json:"name"`
	Text   string    `json:"text,omitempty"`
	Tokens []string  `json:"tokens"`
}

type Document struct {
	Fields       []Field  `json:"fields"`
	UniqueTerms  []string `json:"unique_terms"`
	HashedTerms  []string `json:"hashed_terms"`
	HashedStream string   `json:"hashed_stream"`
}

// Build creates the canonical field order and token streams used by both FTS
// and fallback search.
func Build(title, description, design, notes string, commentBodies []string) (Document, error) {
	comments := strings.Join(commentBodies, "\n")
	fields := []Field{
		{Name: FieldTitle, Text: title},
		{Name: FieldDescription, Text: description},
		{Name: FieldDesign, Text: design},
		{Name: FieldNotes, Text: notes},
		{Name: FieldComments, Text: comments},
	}
	unique := make(map[string]struct{})
	for i := range fields {
		tokens, err := NormalizeTerms(fields[i].Text)
		if err != nil {
			return Document{}, fmt.Errorf("tokenize %s: %w", fields[i].Name, err)
		}
		fields[i].Tokens = tokens
		for _, token := range tokens {
			unique[token] = struct{}{}
		}
	}
	terms := make([]string, 0, len(unique))
	for term := range unique {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	hashed := make([]string, len(terms))
	for i, term := range terms {
		hashed[i] = HashToken(term)
	}
	stream := " "
	if len(hashed) != 0 {
		stream += strings.Join(hashed, " ") + " "
	}
	return Document{Fields: fields, UniqueTerms: terms, HashedTerms: hashed, HashedStream: stream}, nil
}

// NormalizeQuery returns sorted, unique literal query terms.
func NormalizeQuery(input string) ([]string, error) {
	tokens, err := NormalizeTerms(input)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		seen[token] = struct{}{}
	}
	output := make([]string, 0, len(seen))
	for token := range seen {
		output = append(output, token)
	}
	sort.Strings(output)
	return output, nil
}

// NormalizeTerms lowercases Unicode letters/numbers and treats every other
// rune as a boundary. Occurrence order and duplicates are preserved.
func NormalizeTerms(input string) ([]string, error) {
	if !utf8.ValidString(input) {
		return nil, fmt.Errorf("input is not valid UTF-8")
	}
	var output []string
	var current strings.Builder
	flush := func() {
		if current.Len() == 0 {
			return
		}
		output = append(output, current.String())
		current.Reset()
	}
	for _, r := range input {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			current.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	if output == nil {
		return []string{}, nil
	}
	return output, nil
}

func HashToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func ContainsAll(document Document, queryTerms []string) bool {
	available := make(map[string]struct{}, len(document.UniqueTerms))
	for _, term := range document.UniqueTerms {
		available[term] = struct{}{}
	}
	for _, term := range queryTerms {
		if _, ok := available[term]; !ok {
			return false
		}
	}
	return true
}

// Score applies the frozen field weights to normalized term occurrences.
func Score(document Document, queryTerms []string) (int64, []FieldName) {
	query := make(map[string]struct{}, len(queryTerms))
	for _, term := range queryTerms {
		query[term] = struct{}{}
	}
	var score int64
	matched := make([]FieldName, 0)
	for _, field := range document.Fields {
		fieldMatched := false
		weight, _ := fieldWeight(field.Name)
		for _, token := range field.Tokens {
			if _, ok := query[token]; ok {
				score += weight
				fieldMatched = true
			}
		}
		if fieldMatched {
			matched = append(matched, field.Name)
		}
	}
	return score, matched
}

func fieldWeight(name FieldName) (int64, bool) {
	switch name {
	case FieldTitle:
		return fieldWeightTitle, true
	case FieldDescription:
		return fieldWeightDescription, true
	case FieldDesign:
		return fieldWeightDesign, true
	case FieldNotes:
		return fieldWeightNotes, true
	case FieldComments:
		return fieldWeightComments, true
	default:
		return 0, false
	}
}

// Snippet returns the first matched field in canonical priority order, clipped
// by Unicode code points rather than bytes.
func Snippet(document Document, matched []FieldName) string {
	set := make(map[FieldName]struct{}, len(matched))
	for _, name := range matched {
		set[name] = struct{}{}
	}
	for _, field := range document.Fields {
		if _, ok := set[field.Name]; !ok || field.Text == "" {
			continue
		}
		runes := []rune(field.Text)
		if len(runes) > MaxSnippetRunes {
			runes = runes[:MaxSnippetRunes]
		}
		return string(runes)
	}
	return ""
}
