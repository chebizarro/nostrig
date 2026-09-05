package developmentautomation

import "strings"

// ReferenceKind records why a lifecycle reference is authoritative.
type ReferenceKind string

const (
	ReferenceCanonical ReferenceKind = "canonical"
	ReferenceCertified ReferenceKind = "certified"
)

// TaskReference contains the immutable and projected aliases for one task.
// GenericAliases are retained solely so they can be explicitly refused.
type TaskReference struct {
	CanonicalTaskID string   `json:"canonical_task_id"`
	CertifiedAlias  string   `json:"certified_alias,omitempty"`
	GenericAliases  []string `json:"generic_aliases,omitempty"`
}

// ResolvedReference is a lifecycle-safe exact task reference.
type ResolvedReference struct {
	Reference       string        `json:"reference"`
	CanonicalTaskID string        `json:"canonical_task_id"`
	Kind            ReferenceKind `json:"kind"`
}

type referenceCatalog struct {
	references []TaskReference
}

func newReferenceCatalog(references []TaskReference) referenceCatalog {
	copied := make([]TaskReference, len(references))
	for i, reference := range references {
		copied[i] = reference
		copied[i].GenericAliases = append([]string(nil), reference.GenericAliases...)
	}
	return referenceCatalog{references: copied}
}

func (catalog referenceCatalog) resolve(value string) (ResolvedReference, bool) {
	for _, reference := range catalog.references {
		if reference.CanonicalTaskID == value {
			return ResolvedReference{Reference: value, CanonicalTaskID: reference.CanonicalTaskID, Kind: ReferenceCanonical}, true
		}
	}
	matched := ""
	for _, reference := range catalog.references {
		if reference.CertifiedAlias != "" && equalASCIIFold(reference.CertifiedAlias, value) {
			if matched != "" && matched != reference.CanonicalTaskID {
				return ResolvedReference{}, false
			}
			matched = reference.CanonicalTaskID
		}
	}
	if matched != "" {
		return ResolvedReference{Reference: value, CanonicalTaskID: matched, Kind: ReferenceCertified}, true
	}
	// Imported and provisional aliases are deliberately never consulted here.
	// Their local uniqueness is not lifecycle authority.
	return ResolvedReference{}, false
}

func equalASCIIFold(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range len(left) {
		a, b := left[i], right[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func trimMarkdownLine(value string) string {
	return strings.Trim(value, " \t\r")
}
