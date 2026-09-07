package secretscan

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
)

// markers is the union both real call sites use, so the controls exercise the
// same list the production assertions do.
var markers = []string{
	strings.Repeat("a", 64), "nsec", "bunker://", "private_key", "secret_key", "epoch_key",
}

// nip44Payload builds a minimally valid NIP-44 v2 payload of n ciphertext bytes.
func nip44Payload(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, 1+32+n+32)
	raw[0] = nip44Version
	return base64.StdEncoding.EncodeToString(raw)
}

func wrap(content string) string {
	return `{"schema":"s","events":[{"kind":1059,"content":` + strconv.Quote(content) + `}]}`
}

// TestTheScanStillCatchesALeak is the negative control for the flake fix.
//
// Narrowing an assertion to stop it failing at random is only legitimate if it
// still fails on the thing it exists to catch, so every leak the raw-blob scans
// would have caught is planted here and required to fail -- including leaks
// planted inside a gift wrap's content and inside an embedded JSON document,
// the two places the scan does not read as text.
func TestTheScanStillCatchesALeak(t *testing.T) {
	for _, test := range []struct {
		name, document, want string
	}{
		{"secret key in a value", `{"events":[{"kind":1900,"content":"` + strings.Repeat("a", 64) + `"}]}`, "forbidden marker"},
		{"nsec in plaintext content", `{"events":[{"kind":1900,"content":"nsec1abc"}]}`, "forbidden marker"},
		{"bunker reference", `{"signer":"bunker://relay/pubkey"}`, "forbidden marker"},
		{"key field name", `{"result":{"key":"anything"}}`, "forbidden field name"},
		{"epoch key field name", `{"result":{"epoch_key":"x"}}`, "forbidden field name"},
		{"group key field name", `{"result":{"group_key":"x"}}`, "forbidden field name"},
		{"nested in an array", `{"events":[{"kind":1900,"tags":[["p","nsec1abc"]]}]}`, "forbidden marker"},
		// The exemption must not become a hiding place.
		{"plaintext hidden in a wrap", wrap(`{"epoch_key":"deadbeef"}`), "does not decode as base64"},
		{"base64 plaintext in a wrap", wrap(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("leak", 32)))), "version byte"},
		{"empty wrap content", wrap(""), "too short"},
		{"seal content is held to the same proof", `{"events":[{"kind":13,"content":"plain"}]}`, "does not decode as base64"},
		// A request body embedded as a string is walked, not scanned as text.
		{"marker inside an embedded JSON body", `{"event":{"kind":25910,"content":"{\"params\":{\"signer\":\"bunker://relay/x\"}}"}}`, "forbidden marker"},
		{"forbidden field inside an embedded JSON body", `{"event":{"kind":25910,"content":"{\"params\":{\"epoch_key\":\"x\"}}"}}`, "forbidden field name"},
		{"plaintext wrap nested in an embedded JSON body",
			`{"event":{"kind":25910,"content":"{\"params\":{\"distribution_events\":[{\"kind\":1059,\"content\":\"plain\"}]}}"}}`,
			"does not decode as base64"},
		{"not JSON at all", "totally not json", "not JSON"},
		{"no strings to scan", `{"count":1}`, "proved nothing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Scan([]byte(test.document), markers)
			if err == nil {
				t.Fatalf("the scan accepted a document it must refuse: %s", test.document)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("refusal does not name the reason %q: %v", test.want, err)
			}
		})
	}
}

// TestTheScanAcceptsCiphertextThatSpellsAMarker is the flake itself, reproduced
// deterministically. This is the case both call sites were failing on.
func TestTheScanAcceptsCiphertextThatSpellsAMarker(t *testing.T) {
	content := nip44Payload(t, 64)
	spelled := content[:8] + "NSEC" + content[12:]
	if !strings.Contains(strings.ToLower(spelled), "nsec") {
		t.Fatal("the constructed ciphertext does not reproduce the collision")
	}
	// Both real shapes: the wrap in an events list, and the same wrap escaped
	// inside a request body.
	body := `{"params":{"distribution_events":[{"kind":1059,"content":` + strconv.Quote(spelled) + `}]}}`
	document := `{"schema":"s","event":{"kind":25910,"content":` + strconv.Quote(body) + `},` +
		`"events":[{"kind":1059,"content":` + strconv.Quote(spelled) + `}]}`
	result, err := Scan([]byte(document), markers)
	if err != nil {
		t.Fatalf("the scan failed on ciphertext that merely spells a marker: %v", err)
	}
	if result.Opaque != 2 {
		t.Fatalf("opaque=%d, want both copies of the wrap proved opaque", result.Opaque)
	}
}

// TestPubkeyIsNotAForbiddenFieldName pins the exact-match rule. "pubkey" is
// required on every signed event; matching "key" by substring would refuse
// every document in the system.
func TestPubkeyIsNotAForbiddenFieldName(t *testing.T) {
	for _, name := range []string{"pubkey", "keys", "monkey", "public_key_hint"} {
		if ForbiddenFieldName(name) {
			t.Errorf("%q must not be treated as key material", name)
		}
	}
	for _, name := range []string{"key", "KEY", "private_key", "team_epoch_key", "group_key"} {
		if !ForbiddenFieldName(name) {
			t.Errorf("%q must be treated as key material", name)
		}
	}
}

func TestOnlyEncryptionEnvelopeKindsAreExempt(t *testing.T) {
	for _, kind := range []int{1059, 13} {
		if !EncryptedEventKind(kind) {
			t.Errorf("kind %d carries ciphertext and must be exempt", kind)
		}
	}
	for _, kind := range []int{1900, 25910, 30617, 0, 1} {
		if EncryptedEventKind(kind) {
			t.Errorf("kind %d carries plaintext and must be scanned", kind)
		}
	}
}

// TestAScanThatReadsNothingIsAFailure guards the degenerate case: a helper that
// walked an empty document and returned cleanly would pass every call site
// while proving nothing.
func TestAScanThatReadsNothingIsAFailure(t *testing.T) {
	for _, document := range []string{`{}`, `[]`, `{"n":1,"b":true,"z":null}`} {
		if _, err := Scan([]byte(document), markers); err == nil {
			t.Errorf("scanning %s proved nothing but reported success", document)
		}
	}
}

func TestCleanDocumentReportsWhatItRead(t *testing.T) {
	document := `{"schema":"s","pubkey":"` + strings.Repeat("b", 64) + `",` +
		`"events":[{"kind":1059,"content":` + strconv.Quote(nip44Payload(t, 64)) + `}]}`
	result, err := Scan([]byte(document), markers)
	if err != nil {
		t.Fatal(err)
	}
	if result.Opaque != 1 || result.Strings < 2 {
		t.Fatalf("result=%+v", result)
	}
}
