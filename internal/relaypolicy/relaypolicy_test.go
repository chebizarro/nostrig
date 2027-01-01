package relaypolicy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPublicRelaysAreRecognised(t *testing.T) {
	for relayURL, want := range map[string]bool{
		"wss://nos.lol":            true,
		"wss://NOS.LOL/":           true,
		"wss://relay.damus.io":     true,
		"wss://relay.nostr.band/":  true,
		"wss://relay.sharegap.net": false,
		// Other public relays are used.
		"wss://relay.primal.net":           false,
		"wss://purplepag.es":               false,
		"ws://192.168.40.15:17840":         false,
		"wss://notdamus.io":                false,
		"wss://relay.damus.io.example.net": false,
	} {
		if got := Public(relayURL); got != want {
			t.Errorf("Public(%q) = %v, want %v", relayURL, got, want)
		}
		if err := Check(relayURL); errors.Is(err, ErrPublicRelay) != want {
			t.Errorf("Check(%q) = %v, want refusal %v", relayURL, err, want)
		}
	}
}

func TestAllowedKeepsOnlyTheFleetsRelaysInOrder(t *testing.T) {
	got := Allowed([]string{"wss://relay.sharegap.net", "wss://nos.lol", "wss://relay.damus.io", "ws://192.168.40.15:17840"})
	if want := []string{"wss://relay.sharegap.net", "ws://192.168.40.15:17840"}; !slices.Equal(got, want) {
		t.Fatalf("Allowed = %v, want %v", got, want)
	}
}

// Code that hands relay URLs to the pool applies this policy, so the refusal
// cannot be walked around by a new call site.
func TestEveryPoolCallerAppliesThePolicy(t *testing.T) {
	root := filepath.Join("..", "..")
	var offenders []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(source)
			if (strings.Contains(text, ".EnsureRelay(") || strings.Contains(text, ".SubscribeMany(")) &&
				!strings.Contains(text, "relaypolicy.") {
				offenders = append(offenders, path)
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("relay URLs reach the pool without relaypolicy: %v", offenders)
	}
}
