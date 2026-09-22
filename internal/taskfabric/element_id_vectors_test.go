package taskfabric

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateElementIDVectors = flag.Bool("update-element-id-vectors", false, "rewrite the frozen stableMutationID element-id vectors")

const elementIDVectorsPath = "testdata/element-id-vectors.json"

// ElementIDs are content-addressed, wire-visible identities: remote clients and
// the indexer key on them, so a change to how stableMutationID derives one is a
// change every published element ID inherits. Asserting an ElementID by calling
// stableMutationID at test time proves nothing -- drop the NUL separator,
// reorder the parts, or swap the hash and the assertion still passes while the
// wire value silently moves.
//
// So the derivation is frozen against these bytes exactly as the mutation
// contract is frozen against testdata/v1/mutation-contract.json: the vectors
// below are the committed reference, and every ElementID assertion reads its
// expected value from disk via frozenElementID rather than recomputing it.
type elementIDVector struct {
	About     string   `json:"about"`
	Parts     []string `json:"parts"`
	ElementID string   `json:"element_id"`
}

// elementIDVectorInputs lists every stableMutationID part sequence an
// ElementID assertion pins. The ElementID field is filled from the production
// derivation when the file is regenerated under -update-element-id-vectors.
func elementIDVectorInputs() []elementIDVector {
	return []elementIDVector{
		{About: "rich set add skills:rust", Parts: []string{"set", "command-1", "skills", "rust"}},
		{About: "rich set add skills:go", Parts: []string{"set", "command-1", "skills", "go"}},
		{About: "rich set add spec_ids:spec-new", Parts: []string{"set", "command-1", "spec_ids", "spec-new"}},
		{About: "dependency edge task-b blocks", Parts: []string{"edge", "command-1", "task-b", "blocks"}},
	}
}

// TestStableMutationIDRejectsNULInPart pins the discipline the vector above now
// reflects: a part carrying an embedded NUL is rejected at construction. The
// derivation joins parts with a NUL, so "task-b\x00blocks" as one part hashes
// byte-for-byte identically to the two parts "task-b","blocks" -- two distinct
// mutations colliding on the id used for deduplication. Pre-fix this test fails
// because the NUL part is accepted and equals the split id; post-fix it is
// rejected.
func TestStableMutationIDRejectsNULInPart(t *testing.T) {
	split := stableMutationID("edge", "command-1", "task-b", "blocks")
	defer func() {
		if recover() == nil {
			t.Fatalf("stableMutationID accepted a NUL-containing part; it silently collides with the split id %s", split)
		}
	}()
	_ = stableMutationID("edge", "command-1", "task-b\x00blocks")
}

// TestElementIDVectors freezes the stableMutationID derivation. Under
// -update-element-id-vectors it rewrites the committed vectors from the current
// derivation; otherwise it fails the moment the derivation drifts from disk.
func TestElementIDVectors(t *testing.T) {
	vectors := elementIDVectorInputs()
	for i := range vectors {
		vectors[i].ElementID = stableMutationID(vectors[i].Parts...)
	}
	encoded, err := json.MarshalIndent(vectors, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')

	if *updateElementIDVectors {
		if err := os.MkdirAll(filepath.Dir(elementIDVectorsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(elementIDVectorsPath, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stored, err := os.ReadFile(elementIDVectorsPath)
	if err != nil {
		t.Fatalf("read frozen element-id vectors: %v; run go test ./internal/taskfabric -update-element-id-vectors", err)
	}
	if !bytes.Equal(stored, encoded) {
		t.Fatal("stableMutationID element-id derivation changed; if that is intended run go test ./internal/taskfabric -update-element-id-vectors, otherwise a wire-visible identity just moved")
	}
}

// frozenElementID returns the committed ElementID for a stableMutationID part
// sequence. The expected value comes from disk, never from stableMutationID, so
// an assertion built on it catches a derivation change instead of ratifying it.
func frozenElementID(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(elementIDVectorsPath)
	if err != nil {
		t.Fatalf("read frozen element-id vectors: %v; run go test ./internal/taskfabric -update-element-id-vectors", err)
	}
	var vectors []elementIDVector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatalf("decode frozen element-id vectors: %v", err)
	}
	for _, vector := range vectors {
		if len(vector.Parts) != len(parts) {
			continue
		}
		match := true
		for i := range parts {
			if vector.Parts[i] != parts[i] {
				match = false
				break
			}
		}
		if match {
			return vector.ElementID
		}
	}
	t.Fatalf("no frozen element-id vector for parts %q; add it to elementIDVectorInputs and run go test ./internal/taskfabric -update-element-id-vectors", parts)
	return ""
}
