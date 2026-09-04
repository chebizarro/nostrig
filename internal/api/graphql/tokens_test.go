package graphql

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func tokenSecretHash(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}

func validTokenRecord() TokenRecord {
	return TokenRecord{
		ID: "ci", SecretHash: tokenSecretHash("s3cret"),
		RootPrincipal:  strings.ToLower(fixtureSecretKey(31).Public().Hex()),
		GrantReference: "30918:" + strings.Repeat("a", 64) + ":ci-grant",
	}
}

// A credential is a way of presenting an identity, never a place where
// authority is stored. Every field authorization depends on is validated at
// startup so a malformed record is an operator's problem before it is a
// caller's.
func TestTokenRegistryRefusesMalformedRecords(t *testing.T) {
	base := validTokenRecord()
	mutations := map[string]func(TokenRecord) TokenRecord{
		"no id":             func(r TokenRecord) TokenRecord { r.ID = ""; return r },
		"separator in id":   func(r TokenRecord) TokenRecord { r.ID = "a.b"; return r },
		"short hash":        func(r TokenRecord) TokenRecord { r.SecretHash = "abc"; return r },
		"no principal":      func(r TokenRecord) TokenRecord { r.RootPrincipal = ""; return r },
		"invalid principal": func(r TokenRecord) TokenRecord { r.RootPrincipal = "not-a-key"; return r },
		"no grant":          func(r TokenRecord) TokenRecord { r.GrantReference = ""; return r },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			if _, err := NewTokenRegistry([]TokenRecord{mutate(base)}); err == nil {
				t.Fatal("a malformed credential was provisioned")
			}
		})
	}
	if _, err := NewTokenRegistry([]TokenRecord{base, base}); err == nil {
		t.Fatal("a duplicate credential id was provisioned")
	}
	if _, err := NewTokenRegistry([]TokenRecord{base}); err != nil {
		t.Fatalf("a well-formed credential was refused: %v", err)
	}
	// A hex digest is case-insensitive, so an uppercase one is normalized
	// rather than refused: refusing it would be pedantry that an operator
	// would work around by lowercasing by hand.
	upper := base
	upper.SecretHash = strings.ToUpper(base.SecretHash)
	registry, err := NewTokenRegistry([]TokenRecord{upper})
	if err != nil {
		t.Fatalf("an uppercase digest was refused: %v", err)
	}
	if _, err := registry.Verify(TokenPrefix+"ci.s3cret", time.Now()); err != nil {
		t.Fatalf("an uppercase digest did not verify: %v", err)
	}
}

// A credential resolves to the principal and the grant it was issued against,
// and to nothing else.
func TestTokenRegistryVerifiesAProvisionedCredential(t *testing.T) {
	record := validTokenRecord()
	registry, err := NewTokenRegistry([]TokenRecord{record})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	resolved, err := registry.Verify(TokenPrefix+"ci.s3cret", now)
	if err != nil {
		t.Fatalf("a valid credential was refused: %v", err)
	}
	if resolved.RootPrincipal != record.RootPrincipal || resolved.GrantReference != record.GrantReference {
		t.Fatalf("resolved credential = %+v", resolved)
	}
}

// Every refusal below is the same refusal from the caller's side. A valid id
// with a wrong secret must not be distinguishable from an unknown id, or the id
// space becomes an oracle for which credentials exist.
func TestTokenRegistryRefusesEveryInvalidPresentation(t *testing.T) {
	record := validTokenRecord()
	disabled := record
	disabled.ID, disabled.Disabled = "off", true
	expired := record
	expired.ID, expired.ExpiresAt = "old", 1_600_000_000
	registry, err := NewTokenRegistry([]TokenRecord{record, disabled, expired})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	presentations := map[string]string{
		"unknown id":      TokenPrefix + "nope.s3cret",
		"wrong secret":    TokenPrefix + "ci.wrong",
		"no separator":    TokenPrefix + "ci",
		"empty secret":    TokenPrefix + "ci.",
		"wrong prefix":    "bearer_ci.s3cret",
		"empty":           "",
		"disabled":        TokenPrefix + "off.s3cret",
		"locally expired": TokenPrefix + "old.s3cret",
	}
	for name, presented := range presentations {
		t.Run(name, func(t *testing.T) {
			if _, err := registry.Verify(presented, now); err == nil {
				t.Fatal("an invalid credential presentation was accepted")
			}
		})
	}
}

// A credential may be narrowed to repositories, and narrowing can only remove
// reach.
func TestTokenRepositoryNarrowingOnlyRemovesReach(t *testing.T) {
	record := validTokenRecord()
	if !record.Allows("anything") {
		t.Fatal("an unnarrowed credential refused a repository")
	}
	record.Repositories = []string{"30617:a:one"}
	if !record.Allows("30617:a:one") {
		t.Fatal("a narrowed credential refused its own repository")
	}
	if record.Allows("30617:a:two") {
		t.Fatal("a narrowed credential reached beyond its list")
	}
}

// An empty registry answers nothing rather than answering everything.
func TestEmptyTokenRegistryVerifiesNothing(t *testing.T) {
	registry, err := NewTokenRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Verify(TokenPrefix+"ci.s3cret", time.Now()); err == nil {
		t.Fatal("an empty registry accepted a credential")
	}
}
