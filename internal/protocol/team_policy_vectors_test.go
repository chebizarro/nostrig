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

// TestTeamPolicyGoldenVectors is the frozen wire corpus for the team-policy
// contract. Valid vectors are authored by the typed builders in internal/nostr
// (go test ./internal/nostr -run TeamPolicy -update-team-policy); malformed
// vectors are deliberate mutations of them.
func TestTeamPolicyGoldenVectors(t *testing.T) {
	paths, err := filepath.Glob("testdata/team-policy/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 13 {
		t.Fatalf("got %d team-policy vectors, want 13", len(paths))
	}
	for _, path := range paths {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			event := readTeamPolicyVector(t, path)
			decoded, err := DecodeEvent(event)
			valid := strings.HasPrefix(filepath.Base(path), "valid_")
			if valid && err != nil {
				t.Fatalf("valid vector rejected: %v", err)
			}
			if !valid {
				if err == nil {
					t.Fatalf("malformed vector accepted as %T", decoded)
				}
				if !errors.Is(err, ErrInvalidEvent) && !errors.Is(err, ErrUnsupportedSchema) {
					t.Fatalf("malformed vector error = %v, want a protocol rejection", err)
				}
			}
		})
	}
}

// TestUntypedSecurityGrantNowFailsClosed is the regression that closes the
// reservation-only gap: before the typed freeze, `security/grant` fell through
// the generic "operation requires value" rule, so any JSON object was accepted.
func TestUntypedSecurityGrantNowFailsClosed(t *testing.T) {
	event := readTeamPolicyVector(t, "testdata/team-policy/malformed_security_grant_untyped_value.json")

	var body Operation
	if err := json.Unmarshal([]byte(event.Content), &body); err != nil {
		t.Fatal(err)
	}
	if body.Op != OpSecurityGrant || len(body.Value) == 0 {
		t.Fatalf("fixture is not an untyped security/grant: op=%q value=%s", body.Op, body.Value)
	}
	if err := ValidateEvent(event); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("error = %v, want ErrInvalidEvent", err)
	}
}

// TestTeamPolicyVectorsCarryNoSecretMaterial proves the frozen corpus contains
// no private key, no plaintext epoch key, and no NIP-46 bunker secret.
func TestTeamPolicyVectorsCarryNoSecretMaterial(t *testing.T) {
	paths, err := filepath.Glob("testdata/team-policy/*.json")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"nsec", "bunker://", "secret_key", "private_key", "epoch_key", "\\\"key\\\":"}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lowered := strings.ToLower(string(raw))
		for _, needle := range forbidden {
			if strings.Contains(lowered, needle) {
				t.Fatalf("%s contains forbidden token %q", filepath.Base(path), needle)
			}
		}
	}
}

func readTeamPolicyVector(t *testing.T, path string) *gonostr.Event {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode vector %s: %v", filepath.Base(path), err)
	}
	return &event
}
