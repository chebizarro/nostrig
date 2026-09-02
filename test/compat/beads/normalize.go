package beads

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// NormalizeContext carries the run-specific values a normalization may erase.
// Nothing else is available to it, so a rule cannot quietly grow.
type NormalizeContext struct {
	// WorkspaceRoot is the canonical temporary workspace path.
	WorkspaceRoot string
	// Runtime holds the run's resolved runtime values by name: what the
	// harness generated for this run, plus whatever earlier steps bound. A
	// runtime-value rule can erase nothing else.
	Runtime map[string]string
}

var lowerHexPattern = regexp.MustCompile(`^[0-9a-f]{8,}$`)

// Normalize applies every rule declared for one stream, in declaration order.
//
// Normalization is narrow on purpose. A golden that hid volatility with a
// blanket regular expression would also hide a regression that changed the
// same bytes, so every rule names the exact field it erases and fails when
// that field is absent or the wrong shape.
func Normalize(payload []byte, stream Stream, rules []Normalization, ctx NormalizeContext) ([]byte, error) {
	normalized := payload
	for _, rule := range rules {
		if rule.Stream != stream {
			continue
		}
		var err error
		switch rule.Kind {
		case NormalizeWorkspacePath:
			normalized, err = normalizeWorkspacePath(normalized, rule, ctx)
		case NormalizeJSONPointer:
			normalized, err = normalizeJSONObject(normalized, rule, acceptAnyValue)
		case NormalizeRFC3339Field:
			normalized, err = normalizeJSONObject(normalized, rule, acceptRFC3339)
		case NormalizeEventIDField:
			normalized, err = normalizeJSONObject(normalized, rule, acceptLowerHex)
		case NormalizeJSONLPointer:
			normalized, err = normalizeJSONL(normalized, rule)
		case NormalizeJSONLOrder:
			normalized, err = normalizeJSONLOrder(normalized)
		case NormalizeRuntimeValue:
			normalized, err = normalizeRuntimeValue(normalized, rule, ctx)
		default:
			err = fmt.Errorf("normalization kind %q is not permitted", rule.Kind)
		}
		if err != nil {
			return nil, fmt.Errorf("normalize %s with %s %s: %w", stream, rule.Kind, rule.Selector, err)
		}
	}
	return normalized, nil
}

func normalizeWorkspacePath(payload []byte, rule Normalization, ctx NormalizeContext) ([]byte, error) {
	if strings.TrimSpace(ctx.WorkspaceRoot) == "" {
		return nil, fmt.Errorf("no workspace root is available to replace")
	}
	if !bytes.Contains(payload, []byte(ctx.WorkspaceRoot)) {
		// A path rule that matches nothing is either stale or the output
		// stopped naming its workspace. Both deserve a failure.
		return nil, fmt.Errorf("the workspace root %q does not appear in the stream", ctx.WorkspaceRoot)
	}
	return bytes.ReplaceAll(payload, []byte(ctx.WorkspaceRoot), []byte(rule.Replacement)), nil
}

// normalizeJSONLOrder sorts a JSONL stream's records by their canonical bytes.
//
// The records themselves are untouched, so this can only ever hide the order in
// which a stream listed them.
func normalizeJSONLOrder(payload []byte) ([]byte, error) {
	lines := splitJSONLines(payload)
	if len(lines) == 0 {
		return nil, fmt.Errorf("the stream carries no JSONL records")
	}
	rendered := make([][]byte, 0, len(lines))
	for index, line := range lines {
		document, _, err := decodeJSONObject(line)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		encoded, err := canonicalJSON(document)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		rendered = append(rendered, encoded)
	}
	sort.Slice(rendered, func(i, j int) bool { return bytes.Compare(rendered[i], rendered[j]) < 0 })
	return append(bytes.Join(rendered, []byte("\n")), '\n'), nil
}

// normalizeRuntimeValue erases every occurrence of one named runtime value.
//
// It replaces an exact string the harness or an earlier step produced, never a
// pattern, so it cannot erase a field it was not pointed at; and it is the only
// rule that reaches text output, because a per-run task ID appears in a table
// as readily as in a JSON document. A stream that does not contain the value
// fails: the rule is then either stale or the output stopped naming what it
// was written to hide.
func normalizeRuntimeValue(payload []byte, rule Normalization, ctx NormalizeContext) ([]byte, error) {
	value := strings.TrimSpace(ctx.Runtime[rule.Selector])
	if value == "" {
		return nil, fmt.Errorf("runtime value %s is not resolved in this run", rule.Selector)
	}
	if !bytes.Contains(payload, []byte(value)) {
		return nil, fmt.Errorf("the stream does not contain runtime value %s", rule.Selector)
	}
	return bytes.ReplaceAll(payload, []byte(value), []byte(rule.Replacement)), nil
}

// valueCheck validates the value a rule is about to erase, so a rule cannot
// silently paper over a field that changed shape.
type valueCheck func(value any) error

func acceptAnyValue(any) error { return nil }

func acceptRFC3339(value any) error {
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("field is %T, want an RFC 3339 string", value)
	}
	if _, err := time.Parse(time.RFC3339, text); err != nil {
		return fmt.Errorf("field %q is not RFC 3339", text)
	}
	return nil
}

func acceptLowerHex(value any) error {
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("field is %T, want a lowercase hex identifier", value)
	}
	if !lowerHexPattern.MatchString(text) {
		return fmt.Errorf("field %q is not a lowercase hex identifier", text)
	}
	return nil
}

func normalizeJSONObject(payload []byte, rule Normalization, check valueCheck) ([]byte, error) {
	document, trailing, err := decodeJSONObject(payload)
	if err != nil {
		return nil, err
	}
	if err := replaceAtPointer(document, rule.Selector, rule.Replacement, check); err != nil {
		return nil, err
	}
	encoded, err := canonicalJSON(document)
	if err != nil {
		return nil, err
	}
	return append(encoded, trailing...), nil
}

func normalizeJSONL(payload []byte, rule Normalization) ([]byte, error) {
	lines := splitJSONLines(payload)
	if len(lines) == 0 {
		return nil, fmt.Errorf("the stream carries no JSONL records")
	}
	// A selector may be scoped to one record type as
	// "manifest.comment:/id" -- the same vocabulary a semantic comparison
	// uses for ignored fields. Scoping only ever narrows the rule: without
	// it, a field name two record families share, like the identity every
	// record calls "id", could not be erased on one of them without erasing
	// it on the other.
	scope, selector, err := scopedSelector(rule.Selector)
	if err != nil {
		return nil, err
	}
	applied := 0
	rendered := make([][]byte, 0, len(lines))
	for index, line := range lines {
		document, _, err := decodeJSONObject(line)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		if scope != "" && recordType(document) != scope {
			encoded, err := canonicalJSON(document)
			if err != nil {
				return nil, fmt.Errorf("record %d: %w", index+1, err)
			}
			rendered = append(rendered, encoded)
			continue
		}
		// Records legitimately differ by type, so a pointer that a record does
		// not carry is skipped. A pointer no record carries is still an error.
		switch err := replaceAtPointer(document, selector, rule.Replacement, acceptAnyValue); {
		case err == nil:
			applied++
		case isMissingPointer(err):
		default:
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		encoded, err := canonicalJSON(document)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		rendered = append(rendered, encoded)
	}
	if applied == 0 {
		return nil, fmt.Errorf("no record carries the declared field")
	}
	return append(bytes.Join(rendered, []byte("\n")), '\n'), nil
}

// scopedSelector splits an optional record-type scope from a JSONL selector.
// An unscoped selector applies to every record that carries the pointer.
func scopedSelector(selector string) (string, string, error) {
	trimmed := strings.TrimSpace(selector)
	if strings.HasPrefix(trimmed, "/") {
		return "", trimmed, nil
	}
	scope, pointer, ok := strings.Cut(trimmed, ":")
	if !ok || strings.TrimSpace(scope) == "" || !strings.HasPrefix(pointer, "/") {
		return "", "", fmt.Errorf("selector %q must be a JSON pointer or type:pointer", selector)
	}
	return strings.TrimSpace(scope), pointer, nil
}

// missingPointerError distinguishes "this record has no such field" from "this
// pointer is malformed", which the JSONL rule must treat differently.
type missingPointerError struct{ pointer string }

func (e missingPointerError) Error() string { return fmt.Sprintf("pointer %s is absent", e.pointer) }

func isMissingPointer(err error) bool {
	_, ok := err.(missingPointerError)
	return ok
}

// valueAtPointer resolves one RFC 6901 pointer and reports the value it
// addresses, without modifying the document.
func valueAtPointer(document map[string]any, pointer string) (any, error) {
	tokens, err := parsePointer(pointer)
	if err != nil {
		return nil, err
	}
	var container any = document
	for _, token := range tokens {
		switch typed := container.(type) {
		case map[string]any:
			existing, ok := typed[token]
			if !ok {
				return nil, missingPointerError{pointer: pointer}
			}
			container = existing
		case []any:
			position, convErr := strconv.Atoi(token)
			if convErr != nil || position < 0 || position >= len(typed) {
				return nil, missingPointerError{pointer: pointer}
			}
			container = typed[position]
		default:
			return nil, missingPointerError{pointer: pointer}
		}
	}
	return container, nil
}

// replaceAtPointer resolves one RFC 6901 pointer and replaces the value it
// addresses. Only whole-object and array-index traversal is supported; a
// pointer cannot create a field.
func replaceAtPointer(document map[string]any, pointer string, replacement string, check valueCheck) error {
	tokens, err := parsePointer(pointer)
	if err != nil {
		return err
	}
	var container any = document
	for index, token := range tokens {
		last := index == len(tokens)-1
		switch typed := container.(type) {
		case map[string]any:
			existing, ok := typed[token]
			if !ok {
				return missingPointerError{pointer: pointer}
			}
			if last {
				if err := check(existing); err != nil {
					return err
				}
				typed[token] = replacement
				return nil
			}
			container = existing
		case []any:
			position, convErr := strconv.Atoi(token)
			if convErr != nil || position < 0 || position >= len(typed) {
				return missingPointerError{pointer: pointer}
			}
			if last {
				if err := check(typed[position]); err != nil {
					return err
				}
				typed[position] = replacement
				return nil
			}
			container = typed[position]
		default:
			return missingPointerError{pointer: pointer}
		}
	}
	return missingPointerError{pointer: pointer}
}

func parsePointer(pointer string) ([]string, error) {
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("pointer %q must start with /", pointer)
	}
	raw := strings.Split(pointer[1:], "/")
	tokens := make([]string, 0, len(raw))
	for _, token := range raw {
		if token == "" {
			return nil, fmt.Errorf("pointer %q has an empty token", pointer)
		}
		token = strings.ReplaceAll(token, "~1", "/")
		token = strings.ReplaceAll(token, "~0", "~")
		tokens = append(tokens, token)
	}
	return tokens, nil
}

// decodeJSONObject decodes exactly one JSON object and reports the trailing
// whitespace, so normalization preserves a stream's trailing newline.
func decodeJSONObject(payload []byte) (map[string]any, []byte, error) {
	trimmed := bytes.TrimRight(payload, " \t\r\n")
	trailing := payload[len(trimmed):]

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, nil, fmt.Errorf("the stream is not one JSON object: %w", err)
	}
	if decoder.More() {
		return nil, nil, fmt.Errorf("the stream carries more than one JSON value")
	}
	if document == nil {
		return nil, nil, fmt.Errorf("the stream is a null document")
	}
	return document, trailing, nil
}

// canonicalJSON re-encodes with sorted keys and no HTML escaping. Numbers keep
// their literal form because decoding used json.Number.
func canonicalJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, fmt.Errorf("re-encode canonically: %w", err)
	}
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}

func splitJSONLines(payload []byte) [][]byte {
	lines := make([][]byte, 0, 8)
	for _, line := range bytes.Split(payload, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}
