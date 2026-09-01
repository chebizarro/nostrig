package beads

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// recordTypeField is the interchange record discriminator every exported
// record carries.
const recordTypeField = "_type"

// identityFields is the documented stable identity of each interchange record
// type. A type absent here is identified by its "id" field; a record that
// carries neither a type nor an identity is rejected rather than guessed at.
var identityFields = map[string][]string{
	"issue":                 {"id"},
	"memory":                {"id"},
	"manifest.dependency":   {"issue_id", "depends_on_id", "type"},
	"manifest.label":        {"issue_id", "label"},
	"manifest.comment":      {"id"},
	"manifest.import-batch": {"batch_id"},
	"manifest.history":      {"id"},
}

// SemanticOptions declares the operational provenance a comparison ignores.
// Nothing is ignored by default: a field that legitimately differs between two
// exports must be named by the scenario that tolerates it.
type SemanticOptions struct {
	// IgnoreFields are RFC 6901 pointers, relative to one record.
	IgnoreFields []string
}

// CompareSemanticJSONL reports whether two CLI-produced JSONL streams carry the
// same interchange data.
//
// This is not a definition of interchange semantics — internal/beads owns
// that. It answers one narrow question the round-trip scenario asks: after an
// export, a fresh workspace, an import, and a re-export, is the data the same?
// Record order is therefore not significant here, while it remains significant
// for every ordinary golden comparison.
func CompareSemanticJSONL(want, got []byte, options SemanticOptions) error {
	wantRecords, err := semanticRecords(want, options)
	if err != nil {
		return fmt.Errorf("reference stream: %w", err)
	}
	gotRecords, err := semanticRecords(got, options)
	if err != nil {
		return fmt.Errorf("compared stream: %w", err)
	}
	if len(wantRecords) != len(gotRecords) {
		return fmt.Errorf("record count = %d, want %d", len(gotRecords), len(wantRecords))
	}
	for index := range wantRecords {
		if wantRecords[index].identity != gotRecords[index].identity {
			return fmt.Errorf("record %d identity = %s, want %s",
				index, gotRecords[index].identity, wantRecords[index].identity)
		}
		if !bytes.Equal(wantRecords[index].canonical, gotRecords[index].canonical) {
			return fmt.Errorf("record %s differs:\n want %s\n  got %s", wantRecords[index].identity,
				wantRecords[index].canonical, gotRecords[index].canonical)
		}
	}
	return nil
}

type semanticRecord struct {
	identity  string
	canonical []byte
}

func semanticRecords(payload []byte, options SemanticOptions) ([]semanticRecord, error) {
	lines := splitJSONLines(payload)
	records := make([]semanticRecord, 0, len(lines))
	seen := map[string]bool{}

	for index, line := range lines {
		document, _, err := decodeJSONObject(line)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		identity, err := recordIdentity(document)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		// Two records with the same identity would make the comparison
		// order-dependent again, and no interchange stream should contain them.
		if seen[identity] {
			return nil, fmt.Errorf("record %d: duplicate identity %s", index+1, identity)
		}
		seen[identity] = true

		for _, pointer := range options.IgnoreFields {
			if err := removeAtPointer(document, pointer); err != nil && !isMissingPointer(err) {
				return nil, fmt.Errorf("record %d: ignore %s: %w", index+1, pointer, err)
			}
		}
		canonical, err := canonicalJSON(document)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", index+1, err)
		}
		records = append(records, semanticRecord{identity: identity, canonical: canonical})
	}

	sort.Slice(records, func(i, j int) bool { return records[i].identity < records[j].identity })
	return records, nil
}

// recordIdentity is the documented tuple of record type and record identity.
func recordIdentity(document map[string]any) (string, error) {
	recordType, ok := document[recordTypeField].(string)
	if !ok || strings.TrimSpace(recordType) == "" {
		return "", fmt.Errorf("record carries no %s discriminator", recordTypeField)
	}
	fields, known := identityFields[recordType]
	if !known {
		fields = []string{"id"}
	}
	parts := make([]string, 0, len(fields)+1)
	parts = append(parts, recordType)
	for _, field := range fields {
		value, present := document[field]
		if !present {
			return "", fmt.Errorf("%s record has no %s", recordType, field)
		}
		parts = append(parts, fmt.Sprint(value))
	}
	return strings.Join(parts, "\x1f"), nil
}

// removeAtPointer deletes the value one pointer addresses, for the declared
// provenance fields a round trip is allowed to change.
func removeAtPointer(document map[string]any, pointer string) error {
	tokens, err := parsePointer(pointer)
	if err != nil {
		return err
	}
	var container any = document
	for index, token := range tokens {
		last := index == len(tokens)-1
		typed, ok := container.(map[string]any)
		if !ok {
			return missingPointerError{pointer: pointer}
		}
		value, present := typed[token]
		if !present {
			return missingPointerError{pointer: pointer}
		}
		if last {
			delete(typed, token)
			return nil
		}
		container = value
	}
	return missingPointerError{pointer: pointer}
}
