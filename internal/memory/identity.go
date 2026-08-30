// Package memory implements deterministic memory reduction and query-domain
// helpers without coupling memories to task materialization.
package memory

import (
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// IdentitySeed is the canonical input used by protocol memory identities.
type IdentitySeed = protocol.MemoryIdentitySeed

// NormalizeKey delegates to the frozen protocol key normalization rule.
func NormalizeKey(value string) (string, error) { return protocol.NormalizeMemoryKey(value) }

// GenerateKey returns a deterministic content-derived key.
func GenerateKey(seed IdentitySeed) (string, error) { return protocol.GenerateMemoryKey(seed) }

// ID returns the deterministic memory ID for an identity payload.
func ID(repository string, payload protocol.MemoryAppendPayload) (string, error) {
	return protocol.MemoryID(repository, payload)
}

// NormalizeLexicalText is the backend-independent normalization used by later
// lexical filtering/ranking. It deliberately performs no stemming or token
// model inference.
func NormalizeLexicalText(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(value)), " ")
}
