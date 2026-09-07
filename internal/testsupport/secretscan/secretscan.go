// Package secretscan asserts that a JSON document carries no key material.
//
// It exists because the obvious way to write that assertion is wrong, and was
// written twice before anybody noticed. Substring-scanning the raw serialized
// blob for markers like "nsec" reads the NIP-44 ciphertext too, and ciphertext
// is base64: n, s, e and c are all in the alphabet, so a random gift wrap
// eventually spells the marker by accident. Both scans lowercased first, which
// makes each position match with probability (2/64)^4 rather than (1/64)^4 --
// sixteen times more likely -- and across a few kilobytes of wrap that is a
// failure every few hundred runs. Measured at roughly 1-in-291 in cmd/manifest
// and 1-in-175 in internal/taskfabric, always inside the ciphertext, never on
// anything that was actually leaked.
//
// A secret-leak assertion that cries wolf is worse than none: it teaches the
// engineer who hits it to rerun the suite rather than read the failure.
//
// So this package walks the decoded JSON instead, and draws one distinction the
// raw scan could not:
//
//   - Ciphertext is not scanned for markers. It is proved OPAQUE -- valid
//     base64, framed as a NIP-44 v2 payload. That is the stronger claim, not a
//     weaker one: content emitted in the clear fails it whether or not the
//     leaked bytes happen to spell a marker.
//   - Everything else is scanned exactly as before, including the plaintext
//     content of ordinary operation events, which is where a real leak surfaces.
//
// A string that is itself a JSON document is walked as structure rather than
// scanned as text. That is not a refinement: a request envelope embeds the very
// gift wrap it is submitting, so the same ciphertext appears twice and scanning
// the outer string as an opaque blob would reintroduce the flake by the back
// door.
//
// The package is test support only. It proves absence in a document a test
// already has; it never redacts, rewrites, or produces one.
package secretscan

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// nip59SealKind is the NIP-59 seal. A seal only ever travels inside a wrap, so
// it should not reach a document under test at all; it is named here so that if
// one ever did, its content would be held to the same opacity proof rather than
// scanned as though it were plaintext.
const nip59SealKind = 13

// nip44Version is the payload version byte every current wrap carries.
const nip44Version = 2

// Result reports what a scan actually looked at.
//
// Opaque is the number of ciphertext fields exempted from the marker scan.
// Callers are expected to assert it: an exemption that silently widens is how a
// scan stops proving anything, and the count is the only place that shows.
type Result struct {
	Strings int
	Opaque  int
}

// Assert fails the test unless the document is free of every marker. It returns
// the number of ciphertext fields proved opaque so the caller can pin it.
func Assert(t testing.TB, document []byte, markers []string) int {
	t.Helper()
	result, err := Scan(document, markers)
	if err != nil {
		t.Fatalf("%v\ndocument=%s", err, document)
	}
	return result.Opaque
}

// Scan is the assertion as a pure function, so its power can be tested with
// planted leaks instead of being taken on faith.
//
// markers are forbidden VALUES, matched case-insensitively against every string
// the document carries except proved ciphertext. Forbidden FIELD NAMES are a
// fixed rule rather than a caller's choice, because "do not emit a field called
// private_key" is an invariant of the system and not a property of one test.
func Scan(document []byte, markers []string) (Result, error) {
	var decoded any
	if err := json.Unmarshal(document, &decoded); err != nil {
		return Result{}, fmt.Errorf("document is not JSON, so it cannot be scanned field by field: %w", err)
	}
	scan := &scanner{markers: markers}
	if err := scan.walk("", decoded); err != nil {
		return Result{}, err
	}
	if scan.result.Strings == 0 {
		return Result{}, fmt.Errorf("the secret scan visited no string fields, so it proved nothing about the document")
	}
	return scan.result, nil
}

type scanner struct {
	markers []string
	result  Result
}

// ForbiddenFieldName reports a JSON key that must never be emitted at all.
//
// "key" is matched exactly rather than by substring, because "pubkey" is a
// legitimate and required field -- which is why the raw-blob scans had to spell
// this marker `"key":`, punctuation and all, to avoid matching it.
func ForbiddenFieldName(name string) bool {
	lowered := strings.ToLower(strings.TrimSpace(name))
	if lowered == "key" {
		return true
	}
	for _, forbidden := range []string{"private_key", "secret_key", "epoch_key", "group_key"} {
		if strings.Contains(lowered, forbidden) {
			return true
		}
	}
	return false
}

func (s *scanner) walk(path string, node any) error {
	switch value := node.(type) {
	case map[string]any:
		// A signed event is recognized structurally -- a kind beside a content
		// -- rather than by its position in the document, so a wrap nested
		// anywhere is still handled as a wrap.
		opaqueContent := false
		if kind, ok := value["kind"].(float64); ok {
			if _, hasContent := value["content"].(string); hasContent && EncryptedEventKind(int(kind)) {
				opaqueContent = true
			}
		}
		for _, name := range sortedKeys(value) {
			if ForbiddenFieldName(name) {
				return fmt.Errorf("document carries forbidden field name %q at %s", name, path)
			}
			child := path + "." + name
			if opaqueContent && name == "content" {
				if err := s.assertOpaque(child, value[name].(string)); err != nil {
					return err
				}
				continue
			}
			if err := s.walk(child, value[name]); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range value {
			if err := s.walk(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case string:
		if nested, ok := decodeNestedJSON(value); ok {
			return s.walk(path+"(json)", nested)
		}
		s.result.Strings++
		lowered := strings.ToLower(value)
		for _, marker := range s.markers {
			marker = strings.TrimSpace(marker)
			if marker == "" {
				continue
			}
			if strings.Contains(lowered, strings.ToLower(marker)) {
				return fmt.Errorf("document contains forbidden marker %q at %s", marker, path)
			}
		}
	}
	return nil
}

// EncryptedEventKind names the kinds whose content is ciphertext by
// construction. Nothing else is exempt from the marker scan.
func EncryptedEventKind(kind int) bool {
	return kind == protocol.KindGiftWrap || kind == nip59SealKind
}

// assertOpaque proves a field exempted from the marker scan really is
// ciphertext, which is what makes exempting it safe.
//
// Plaintext cannot pass: an operation event's content is JSON, and "{" is not a
// base64 character.
func (s *scanner) assertOpaque(path, content string) error {
	raw, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return fmt.Errorf("%s is exempt from the marker scan only because it must be NIP-44 "+
			"ciphertext, but it does not decode as base64: %w", path, err)
	}
	// NIP-44 v2 frames a payload as version(1) || nonce(32) || ciphertext || mac(32),
	// and the ciphertext covers at least a two-byte length prefix.
	const version, nonce, mac = 1, 32, 32
	if len(raw) < version+nonce+2+mac {
		return fmt.Errorf("%s is too short to be a NIP-44 payload at %d bytes", path, len(raw))
	}
	if raw[0] != nip44Version {
		return fmt.Errorf("%s must be NIP-44 v2 ciphertext, but its version byte is %d -- "+
			"content that is not encrypted is not exempt from the secret scan", path, raw[0])
	}
	s.result.Opaque++
	return nil
}

// decodeNestedJSON reports a string whose content is a JSON object or array.
//
// Only those two are treated as structure. A bare JSON scalar -- "123", "true",
// or any quoted string -- carries no fields to walk, so it stays a value and is
// scanned as one.
func decodeNestedJSON(value string) (any, bool) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var nested any
	if err := json.Unmarshal([]byte(trimmed), &nested); err != nil {
		return nil, false
	}
	switch nested.(type) {
	case map[string]any, []any:
		return nested, true
	}
	return nil, false
}

func sortedKeys(m map[string]any) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
