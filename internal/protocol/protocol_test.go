package protocol

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func TestGoldenEventVectors(t *testing.T) {
	paths, err := filepath.Glob("testdata/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 12 {
		t.Fatalf("got %d golden vectors, want 12", len(paths))
	}
	for _, path := range paths {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var event gonostr.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatalf("decode golden event: %v", err)
			}
			decoded, err := DecodeEvent(&event)
			valid := strings.HasPrefix(filepath.Base(path), "valid_")
			if valid && err != nil {
				t.Fatalf("valid vector rejected: %v", err)
			}
			if !valid && err == nil {
				t.Fatalf("malformed vector accepted as %T", decoded)
			}
		})
	}
}

func TestGoldenVectorsDecodeTypedSchemas(t *testing.T) {
	tests := []struct {
		name string
		path string
		kind int
	}{
		{"operation", "testdata/valid_operation.json", KindOperation},
		{"entity", "testdata/valid_entity.json", KindCollaborationEntity},
		{"checkpoint", "testdata/valid_checkpoint.json", KindTaskCheckpoint},
		{"presence", "testdata/valid_presence.json", KindPresence},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw, err := os.ReadFile(test.path)
			if err != nil {
				t.Fatal(err)
			}
			var event gonostr.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if int(event.Kind) != test.kind {
				t.Fatalf("kind = %d, want %d", event.Kind, test.kind)
			}
			decoded, err := DecodeEvent(&event)
			if err != nil {
				t.Fatal(err)
			}
			switch test.kind {
			case KindOperation:
				if _, ok := decoded.(*Operation); !ok {
					t.Fatalf("decoded %T", decoded)
				}
			case KindCollaborationEntity:
				if _, ok := decoded.(*CollaborationEntity); !ok {
					t.Fatalf("decoded %T", decoded)
				}
			case KindTaskCheckpoint:
				if _, ok := decoded.(*TaskCheckpointV3); !ok {
					t.Fatalf("decoded %T", decoded)
				}
			case KindPresence:
				if _, ok := decoded.(*Presence); !ok {
					t.Fatalf("decoded %T", decoded)
				}
			}
		})
	}
}

func TestUnknownSchemaFailsClosed(t *testing.T) {
	raw, err := os.ReadFile("testdata/malformed_entity_unknown_schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if err := ValidateEvent(&event); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("error = %v, want ErrUnsupportedSchema", err)
	}
}

func TestDuplicateJSONFieldsFailClosed(t *testing.T) {
	raw, err := os.ReadFile("testdata/valid_presence.json")
	if err != nil {
		t.Fatal(err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	event.Content = strings.Replace(event.Content,
		`{"schema":"manifest.presence.v1",`,
		`{"schema":"manifest.presence.v1","schema":"manifest.presence.v1",`, 1)
	if err := ValidateEvent(&event); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("error = %v, want ErrInvalidEvent", err)
	}
}

func TestPerKindSizeLimits(t *testing.T) {
	tests := []struct {
		kind int
		max  int
	}{
		{KindOperation, MaxOperationBytes},
		{KindCollaborationEntity, MaxEntityBytes},
		{KindTaskCheckpoint, MaxCheckpointBytes},
		{KindPresence, MaxPresenceBytes},
	}
	for _, test := range tests {
		event := &gonostr.Event{Kind: gonostr.Kind(test.kind), Content: strings.Repeat("x", test.max+1)}
		if err := ValidateEvent(event); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("kind %d error = %v, want ErrInvalidEvent", test.kind, err)
		}
	}
}

func TestDValueRoundTrip(t *testing.T) {
	scope := "30617:" + strings.Repeat("a", 64) + ":manifest/repo"
	got, err := EntityDValue(EntityProject, scope, "project:one")
	if err != nil {
		t.Fatal(err)
	}
	want := "project:30617%3A" + strings.Repeat("a", 64) + "%3Amanifest%2Frepo:project%3Aone"
	if got != want {
		t.Fatalf("d = %q, want %q", got, want)
	}
	parsed, err := ParseDValue(got)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Namespace != "project" || parsed.Scope != scope || parsed.ID != "project:one" {
		t.Fatalf("parsed = %#v", parsed)
	}
	if _, err := ParseDValue(strings.Replace(got, "%3A", "%3a", 1)); err == nil {
		t.Fatal("non-canonical lowercase percent escape accepted")
	}
}

func TestOperationVocabulary(t *testing.T) {
	family, ok := OpClaimGrant.Family()
	if !ok || family != FamilyClaim {
		t.Fatalf("claim/grant family = %q, %v", family, ok)
	}
	if domain, ok := OpClaimGrant.Domain(); !ok || domain != DomainTask {
		t.Fatalf("claim/grant domain = %q, %v", domain, ok)
	}
	if OperationName("future/op").Valid() {
		t.Fatal("unknown operation accepted")
	}
}

func TestFrontierDigest(t *testing.T) {
	frontier := []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}
	const want = "f5404fd407075eb9ef6261cbfc12da4cbe2906c3a04dcffd2be12daa6a475c89"
	if got := FrontierDigest(frontier); got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

// TestMaxSealedContentBytesTripwire asserts that MaxSealedContentBytes stays
// below the threshold where a validated sealed record could carry a plaintext
// entering the non-interoperable NIP-44 >= 2^16 extended-length branch.
//
// A 65535-byte plaintext (the spec maximum) produces a base64 sealed record of
// 87472 bytes. No sealed record above that threshold can be read by the
// vendored reference implementation (nostr-tools). If this test goes red,
// re-read docs/designs/nip44-extended-length-branch.md (nostrig-c6t5 / jy0r)
// before raising MaxSealedContentBytes further.
func TestMaxSealedContentBytesTripwire(t *testing.T) {
	const threshold = 87472
	if MaxSealedContentBytes >= threshold {
		t.Fatalf("MaxSealedContentBytes = %d >= %d: a sealed record could carry a plaintext reaching the NIP-44 >= 2^16 extended-length branch; see docs/designs/nip44-extended-length-branch.md", MaxSealedContentBytes, threshold)
	}
}
