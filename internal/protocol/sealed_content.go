package protocol

import (
	"encoding/base64"
	"fmt"
	"strings"
)

const (
	// SchemaSealedContentV1 frames one NIP-44 v2 payload sealed under a team
	// epoch key.
	SchemaSealedContentV1 = "manifest.sealed-content.v1"
	// SchemaMemoryContentV1 is the typed plaintext a sealed memory carries.
	SchemaMemoryContentV1 = "manifest.memory-content.v1"
	// MaxSealedContentBytes bounds the base64 payload. It is deliberately well
	// under MaxOperationBytes so a sealed record cannot be the reason an
	// otherwise valid operation is rejected for size.
	MaxSealedContentBytes = 48 << 10
)

// SealedContentV1 is the wire form of content encrypted under a team epoch key.
//
// team and epoch are plaintext on purpose: a member has to know which key to
// try before trying it, and a removed member learns nothing from them that the
// public rotation event did not already say.
//
// Validation here is keyless and structural. Every node validates the frame;
// only a holder of the epoch key can open it. That split is what lets relays
// and indexers reject a client that writes plaintext into a field the schema
// calls ciphertext, without any of them holding a key.
type SealedContentV1 struct {
	Schema     string `json:"schema"`
	Team       string `json:"team"`
	Epoch      uint64 `json:"epoch"`
	Ciphertext string `json:"ciphertext"`
}

// MemoryContentV1 is the plaintext sealed inside a memory's SealedContentV1.
//
// The first five fields are not payload; they are the binding. NIP-44 v2 has no
// associated data, and every record in one team and epoch is sealed under the
// same key, so a member could otherwise lift another member's ciphertext into
// an operation of their own and re-attribute it. Carrying the binding inside
// the plaintext and checking it on open is AAD implemented where the cipher
// does not offer it.
type MemoryContentV1 struct {
	Schema     string   `json:"schema"`
	Repository string   `json:"repository"`
	MemoryID   string   `json:"memory_id"`
	Team       string   `json:"team"`
	Epoch      uint64   `json:"epoch"`
	Title      string   `json:"title,omitempty"`
	Body       string   `json:"body,omitempty"`
	Tags       []string `json:"tags,omitempty"`
}

// ValidateSealedContent checks everything about a sealed record that can be
// checked without the key.
//
// It cannot and does not check that the ciphertext decrypts: a node without the
// epoch key must still be able to accept the event. What it can check is that
// the field is ciphertext at all, which is the rule a buggy or hostile client
// would break.
func ValidateSealedContent(sealed *SealedContentV1) error {
	if sealed == nil {
		return fmt.Errorf("sealed content is required")
	}
	if sealed.Schema != SchemaSealedContentV1 {
		return fmt.Errorf("sealed content schema must be %s", SchemaSealedContentV1)
	}
	if err := validateTeamEntityCoordinate(sealed.Team); err != nil {
		return fmt.Errorf("sealed content team: %w", err)
	}
	if sealed.Epoch == 0 {
		return fmt.Errorf("sealed content epoch must be positive")
	}
	if !validSealedCiphertext(sealed.Ciphertext) {
		return fmt.Errorf("sealed content ciphertext must be a NIP-44 v2 payload; plaintext content is forbidden")
	}
	return nil
}

// validateTeamEntityCoordinate accepts the kind-30910 team coordinate used as a
// memory's team scope_ref, which is the same shape a sealed record names.
func validateTeamEntityCoordinate(value string) error {
	parts := strings.SplitN(value, ":", 3)
	kind, err := coordinateKind(value)
	if err != nil || kind != KindCollaborationEntity || len(parts) != 3 {
		return fmt.Errorf("must be a kind %d team coordinate", KindCollaborationEntity)
	}
	d, err := ParseDValue(parts[2])
	if err != nil || d.Namespace != "team" {
		return fmt.Errorf("must be a canonical team coordinate")
	}
	return nil
}

// validSealedCiphertext reports whether value is a base64 NIP-44 version-2
// payload. NIP-44 v2 frames a payload as version(1) || nonce(32) ||
// ciphertext || mac(32), and the ciphertext covers at least a two-byte length
// prefix, so 99 bytes is the shortest possible well-formed payload.
func validSealedCiphertext(value string) bool {
	if value == "" || len(value) > MaxSealedContentBytes {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	if len(raw) < 99 {
		return false
	}
	return raw[0] == 2
}
