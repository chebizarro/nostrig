package graphql

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// MinHMACKeyBytes is the shortest secret this service will accept for the
// preparation-token key. A short key is a forgeable one.
const MinHMACKeyBytes = 32

// SecretKeyring holds the process's own local secrets.
//
// Every key is derived from one root secret with a purpose label, so two
// unrelated uses can never end up sharing a key: a preparation token forged
// from a subscription cursor key would be a mutation authorized by a read.
type SecretKeyring struct {
	root []byte
}

// Purpose labels. They are on the wire only as part of a derivation, never
// alone, and are fixed strings so a purpose cannot be chosen by an input.
const (
	purposePreparationToken = "manifest.api.preparation-token.v1"
	purposeGenerationCursor = "manifest.api.generation-cursor.v1"
)

// NewSecretKeyring validates a root secret.
func NewSecretKeyring(root []byte) (*SecretKeyring, error) {
	if len(root) < MinHMACKeyBytes {
		return nil, fmt.Errorf("the API secret must be at least %d bytes; a shorter one is forgeable", MinHMACKeyBytes)
	}
	return &SecretKeyring{root: append([]byte(nil), root...)}, nil
}

// LoadSecretKeyringFile reads the root secret from an owner-only file.
//
// A secret in an environment variable is disclosed by process listings,
// container inspection, and any log that records how a process was started;
// this mirrors the rule the shared signer already applies to its NIP-46 client
// secret rather than inventing a weaker one for the same class of value.
func LoadSecretKeyringFile(path string) (*SecretKeyring, error) {
	raw, err := readOwnerOnlyFile(path, "API secret")
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) >= MinHMACKeyBytes {
		return NewSecretKeyring(decoded)
	}
	return NewSecretKeyring([]byte(trimmed))
}

// Sign produces the authentication tag for one purpose over one message.
func (k *SecretKeyring) Sign(purpose string, message []byte) []byte {
	mac := hmac.New(sha256.New, k.derive(purpose))
	mac.Write(message)
	return mac.Sum(nil)
}

// Verify checks a tag in constant time.
func (k *SecretKeyring) Verify(purpose string, message, tag []byte) bool {
	return hmac.Equal(k.Sign(purpose, message), tag)
}

func (k *SecretKeyring) derive(purpose string) []byte {
	mac := hmac.New(sha256.New, k.root)
	mac.Write([]byte(purpose))
	return mac.Sum(nil)
}

// LoadTokenFile reads provisioned credentials from an owner-only JSON file.
func LoadTokenFile(path string) (*TokenRegistry, error) {
	raw, err := readOwnerOnlyFile(path, "API token file")
	if err != nil {
		return nil, err
	}
	var records []TokenRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("parse API token file %s: %w", path, err)
	}
	return NewTokenRegistry(records)
}

// readOwnerOnlyFile refuses the two states that make a secret file worth less
// than no file at all: readable beyond its owner, and empty.
//
// A secret readable by group or other is a secret shared with every process on
// the host. An empty file is a secret that was never written -- a failed
// provisioning step or a truncated mount -- and continuing would silently
// establish trust no operator intended.
func readOwnerOnlyFile(path, label string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("a %s path is required", label)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s %s is a directory", label, path)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, fmt.Errorf("%s %s is mode %04o and readable beyond its owner; set it to 0400", label, path, mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("%s %s is empty", label, path)
	}
	return raw, nil
}
