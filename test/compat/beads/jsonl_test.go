package beads

import (
	"strings"
	"testing"
)

const (
	issueA = `{"_type":"issue","id":"bd-a3f8","title":"Alpha","updated_at":"2026-01-01T00:00:00Z"}`
	issueB = `{"_type":"issue","id":"bd-b112","title":"Beta","updated_at":"2026-01-01T00:00:00Z"}`
	label  = `{"_type":"manifest.label","issue_id":"bd-a3f8","label":"blue"}`
)

func stream(records ...string) []byte {
	return []byte(strings.Join(records, "\n") + "\n")
}

// A round trip is allowed to reorder records: export order is a projection
// detail, while the data must be identical.
func TestSemanticComparisonIgnoresRecordOrder(t *testing.T) {
	if err := CompareSemanticJSONL(stream(issueA, label, issueB), stream(issueB, issueA, label), SemanticOptions{}); err != nil {
		t.Fatalf("reordered but identical streams must compare equal: %v", err)
	}
}

// Reordering is the only tolerance. A changed field is a real difference.
func TestSemanticComparisonDetectsChangedFields(t *testing.T) {
	changed := `{"_type":"issue","id":"bd-a3f8","title":"Renamed","updated_at":"2026-01-01T00:00:00Z"}`
	err := CompareSemanticJSONL(stream(issueA, issueB), stream(changed, issueB), SemanticOptions{})
	if err == nil {
		t.Fatal("a changed field must fail the comparison")
	}
	if !strings.Contains(err.Error(), "bd-a3f8") {
		t.Errorf("the failure must name the record: %v", err)
	}
}

func TestSemanticComparisonDetectsMissingRecords(t *testing.T) {
	if err := CompareSemanticJSONL(stream(issueA, issueB), stream(issueA), SemanticOptions{}); err == nil {
		t.Fatal("a dropped record must fail the comparison")
	}
}

// Provenance that legitimately changes across a round trip must be named by
// the scenario; nothing is ignored by default.
func TestOnlyDeclaredProvenanceIsIgnored(t *testing.T) {
	reimported := `{"_type":"issue","id":"bd-a3f8","title":"Alpha","updated_at":"2026-02-09T12:00:00Z"}`
	if err := CompareSemanticJSONL(stream(issueA), stream(reimported), SemanticOptions{}); err == nil {
		t.Fatal("an undeclared difference must fail")
	}
	if err := CompareSemanticJSONL(stream(issueA), stream(reimported),
		SemanticOptions{IgnoreFields: []string{"/updated_at"}}); err != nil {
		t.Fatalf("a declared provenance field must be ignorable: %v", err)
	}
}

// Two records with one identity would make the comparison order-dependent
// again, and no interchange stream should contain them.
func TestDuplicateIdentitiesAreRejected(t *testing.T) {
	if err := CompareSemanticJSONL(stream(issueA, issueA), stream(issueA, issueA), SemanticOptions{}); err == nil {
		t.Fatal("duplicate record identities must be rejected")
	}
}

// Identity is the documented type-plus-key tuple, so records of different
// types never collide and a record must declare its type.
func TestRecordsMustCarryATypeAndItsIdentityFields(t *testing.T) {
	cases := map[string]string{
		"no discriminator": `{"id":"bd-a3f8"}`,
		"no identity":      `{"_type":"manifest.label","issue_id":"bd-a3f8"}`,
		"not an object":    `["bd-a3f8"]`,
		"not json":         `bd-a3f8`,
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			if err := CompareSemanticJSONL(stream(record), stream(record), SemanticOptions{}); err == nil {
				t.Fatal("an unidentifiable record must be rejected")
			}
		})
	}
}

// A dependency is identified by its whole edge, so two edges between the same
// pair with different relations are distinct records rather than a duplicate.
func TestCompositeIdentitiesDistinguishRelatedRecords(t *testing.T) {
	blocks := `{"_type":"manifest.dependency","issue_id":"a","depends_on_id":"b","type":"blocks"}`
	related := `{"_type":"manifest.dependency","issue_id":"a","depends_on_id":"b","type":"related"}`
	if err := CompareSemanticJSONL(stream(blocks, related), stream(related, blocks), SemanticOptions{}); err != nil {
		t.Fatalf("distinct edges must compare equal regardless of order: %v", err)
	}
}

// Key order inside a record is a serialization detail, not data.
func TestKeyOrderInsideARecordIsNotData(t *testing.T) {
	reordered := `{"updated_at":"2026-01-01T00:00:00Z","title":"Alpha","id":"bd-a3f8","_type":"issue"}`
	if err := CompareSemanticJSONL(stream(issueA), stream(reordered), SemanticOptions{}); err != nil {
		t.Fatalf("key order must not be data: %v", err)
	}
}

// Blank lines are stream framing, not records.
func TestBlankLinesAreNotRecords(t *testing.T) {
	padded := []byte(issueA + "\n\n" + issueB + "\n")
	if err := CompareSemanticJSONL(stream(issueA, issueB), padded, SemanticOptions{}); err != nil {
		t.Fatalf("blank framing lines must be ignored: %v", err)
	}
}
