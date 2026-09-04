package graphql

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// TokenPrefix is the fixed prefix of every derived API credential. It exists so
// a leaked secret is recognizable in a log or a paste and can be revoked
// without guessing what it was.
const TokenPrefix = "manifest_api_"

// TokenRecord is one locally provisioned derived credential.
//
// A token is never a principal. It names the principal it was issued for and
// the exact on-Nostr grant it was issued against, and both are re-resolved on
// every request: the token is a convenience for presenting an identity, not a
// second place where authority is stored. There is deliberately no issuance
// API -- a credential this service could mint for itself would be authority
// this service holds.
type TokenRecord struct {
	// ID is the public half of the credential and the lookup key.
	ID string `json:"id" yaml:"id"`
	// SecretHash is the lowercase hex SHA-256 of the secret half. The secret
	// itself is never stored, logged, or placed in audit data.
	SecretHash string `json:"secret_hash" yaml:"secret_hash"`
	// RootPrincipal is the principal this credential may present. Authorization
	// must resolve to exactly this key or the request is refused.
	RootPrincipal string `json:"root_principal" yaml:"root_principal"`
	// GrantReference is the exact grant the credential was issued against. It
	// is mandatory: a credential with no grant would be an identity that
	// outlives every revocation.
	GrantReference string `json:"grant_reference" yaml:"grant_reference"`
	// Repositories optionally narrows the credential further. It can only
	// remove reach; it never adds any.
	Repositories []string `json:"repositories,omitempty" yaml:"repositories,omitempty"`
	Disabled     bool     `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	// ExpiresAt optionally retires the credential locally. Local expiry is a
	// convenience on top of the grant's own lifetime, never a substitute for it.
	ExpiresAt int64 `json:"expires_at,omitempty" yaml:"expires_at,omitempty"`
}

// TokenRegistry is the read-only set of provisioned credentials.
type TokenRegistry struct {
	records map[string]TokenRecord
}

// NewTokenRegistry validates and indexes provisioned credentials. Every field
// that authorization depends on is checked here rather than at request time, so
// a malformed record is a startup failure instead of a runtime surprise.
func NewTokenRegistry(records []TokenRecord) (*TokenRegistry, error) {
	registry := &TokenRegistry{records: make(map[string]TokenRecord, len(records))}
	for index, record := range records {
		record.ID = strings.TrimSpace(record.ID)
		record.SecretHash = strings.ToLower(strings.TrimSpace(record.SecretHash))
		record.RootPrincipal = strings.ToLower(strings.TrimSpace(record.RootPrincipal))
		record.GrantReference = strings.TrimSpace(record.GrantReference)
		switch {
		case record.ID == "":
			return nil, fmt.Errorf("api token %d has no id", index)
		case strings.ContainsAny(record.ID, ". \t\n"):
			return nil, fmt.Errorf("api token %q id must not contain a separator or whitespace", record.ID)
		case !lowercaseHex(record.SecretHash, 64):
			return nil, fmt.Errorf("api token %q secret_hash must be a lowercase SHA-256 hex digest", record.ID)
		case !lowercaseHex(record.RootPrincipal, 64):
			return nil, fmt.Errorf("api token %q root_principal must be a lowercase 32-byte hex public key", record.ID)
		case record.GrantReference == "":
			// Fail closed. A credential with no grant reference would be an
			// identity backed by nothing on Nostr, and revoking the grant it
			// was informally associated with would not revoke it.
			return nil, fmt.Errorf("api token %q must name the exact grant it was issued against", record.ID)
		}
		if _, duplicate := registry.records[record.ID]; duplicate {
			return nil, fmt.Errorf("api token %q is provisioned twice", record.ID)
		}
		registry.records[record.ID] = record
	}
	return registry, nil
}

// Len reports how many credentials are provisioned. It never exposes one.
func (r *TokenRegistry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.records)
}

// Verify resolves a presented bearer credential.
//
// The comparison is over digests in constant time, and every refusal below is
// the same refusal from the caller's side: a valid id with a wrong secret must
// not be distinguishable from an unknown id, or the id space becomes an oracle.
func (r *TokenRegistry) Verify(presented string, now time.Time) (TokenRecord, error) {
	refuse := func() (TokenRecord, error) {
		return TokenRecord{}, apiError(CodeUnauthenticated, "the presented API credential is not valid")
	}
	if r == nil || len(r.records) == 0 {
		return refuse()
	}
	presented = strings.TrimSpace(presented)
	if !strings.HasPrefix(presented, TokenPrefix) {
		return refuse()
	}
	id, secret, found := strings.Cut(strings.TrimPrefix(presented, TokenPrefix), ".")
	if !found || strings.TrimSpace(id) == "" || secret == "" {
		return refuse()
	}
	record, known := r.records[id]
	digest := sha256.Sum256([]byte(secret))
	presentedHash := hex.EncodeToString(digest[:])
	expected := record.SecretHash
	if !known {
		// A comparison is still performed against a fixed-width placeholder so
		// an unknown id and a wrong secret cost the same.
		expected = strings.Repeat("0", 64)
	}
	if subtle.ConstantTimeCompare([]byte(presentedHash), []byte(expected)) != 1 || !known {
		return refuse()
	}
	if record.Disabled {
		return refuse()
	}
	if record.ExpiresAt != 0 && now.UTC().Unix() >= record.ExpiresAt {
		return refuse()
	}
	return record, nil
}

// Allows reports whether a credential may address a repository at all. It can
// only narrow: an empty list is every repository the grant itself admits.
func (t TokenRecord) Allows(repository string) bool {
	repository = strings.TrimSpace(repository)
	if len(t.Repositories) == 0 {
		return true
	}
	for _, allowed := range t.Repositories {
		if strings.TrimSpace(allowed) == repository {
			return true
		}
	}
	return false
}

func lowercaseHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}
