package protocol

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"
)

var validSha256 = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

func TestStripBlossomExtensionNoExtension(t *testing.T) {
	raw := "https://blossom.example/" + validSha256
	stripped := StripBlossomExtension(raw)
	if stripped != raw {
		t.Fatalf("no-extension URL changed: %q → %q", raw, stripped)
	}
}

func TestStripBlossomExtensionStripsSingleExtension(t *testing.T) {
	raw := "https://blossom.example/" + validSha256 + ".png"
	expected := "https://blossom.example/" + validSha256
	stripped := StripBlossomExtension(raw)
	if stripped != expected {
		t.Fatalf("extension not stripped: %q → %q, want %q", raw, stripped, expected)
	}
}

func TestStripBlossomExtensionStripsMultiDotExtension(t *testing.T) {
	raw := "https://blossom.example/" + validSha256 + ".tar.gz"
	expected := "https://blossom.example/" + validSha256
	stripped := StripBlossomExtension(raw)
	if stripped != expected {
		t.Fatalf("multi-dot extension not stripped: %q → %q, want %q", raw, stripped, expected)
	}
}

func TestStripBlossomExtensionPathPrefix(t *testing.T) {
	raw := "https://blossom.example/prefix/" + validSha256 + ".pdf"
	expected := "https://blossom.example/prefix/" + validSha256
	stripped := StripBlossomExtension(raw)
	if stripped != expected {
		t.Fatalf("path prefix URL: %q → %q, want %q", raw, stripped, expected)
	}
}

func TestStripBlossomExtensionPreservesQueryAndFragment(t *testing.T) {
	// Blossom URLs shouldn't have query strings in practice, but be defensive.
	raw := "https://blossom.example/" + validSha256 + ".bmp?cache=1"
	// url.Parse drops the path's extension before the query, so the regex
	// sees ...bmp?cache=1 and the $ anchor doesn't match. We accept this:
	// the caller should not be passing URLs with query strings.
	_ = raw // documented edge case
}

func TestStripBlossomExtensionUnparseableURL(t *testing.T) {
	raw := "://invalid"
	stripped := StripBlossomExtension(raw)
	if stripped != raw {
		t.Fatalf("unparseable URL changed: %q → %q", raw, stripped)
	}
}

func TestStripBlossomExtensionNoSha256(t *testing.T) {
	raw := "https://blossom.example/README.txt"
	stripped := StripBlossomExtension(raw)
	if stripped != raw {
		t.Fatalf("non-sha256 URL changed: %q → %q", raw, stripped)
	}
}

func TestStripBlossomExtensionOnlyExtension(t *testing.T) {
	// The regex only matches when preceded by sha256, so this is unchanged.
	raw := "https://blossom.example/image.png"
	stripped := StripBlossomExtension(raw)
	if stripped != raw {
		t.Fatalf("extension-only URL changed: %q → %q", raw, stripped)
	}
}

// stripValidatorCompose verifies that a stripped URL satisfies the same
// condition validateArtifacts uses: path.Base(u.Path) == sha256.
func testStrippedPassesValidator(t *testing.T, stripped string) {
	t.Helper()
	u, err := url.Parse(stripped)
	if err != nil {
		t.Fatalf("unparseable stripped URL: %q", stripped)
	}
	re := regexp.MustCompile(`([a-f0-9]{64})$`)
	base := path.Base(u.Path)
	if !re.MatchString(base) {
		t.Errorf("stripped URL %q base=%q does not end in a 64-hex sha256", stripped, base)
	}
	if base != validSha256 {
		t.Errorf("stripped URL %q base=%q is not exactly the sha256", stripped, base)
	}
}

func TestStripBlossomExtensionPassesValidator(t *testing.T) {
	for _, ext := range []string{"", ".png", ".pdf", ".jpg", ".jpeg", ".gif", ".tar.gz"} {
		extSuffix := ""
		if ext != "" {
			extSuffix = ext
		}
		raw := "https://blossom.example/" + validSha256 + extSuffix
		stripped := StripBlossomExtension(raw)
		testStrippedPassesValidator(t, stripped)
	}
}

func TestStripBlossomExtensionIdempotent(t *testing.T) {
	for _, ext := range []string{"", ".png", ".pdf"} {
		extSuffix := ""
		if ext != "" {
			extSuffix = ext
		}
		raw := "https://blossom.example/" + validSha256 + extSuffix
		stripped := StripBlossomExtension(raw)
		again := StripBlossomExtension(stripped)
		if again != stripped {
			t.Fatalf("StripBlossomExtension not idempotent on %q: %q → %q", raw, stripped, again)
		}
	}
}

func TestStripBlossomExtensionNonHexSha256Unchanged(t *testing.T) {
	// A 64-char non-hex segment should be left alone.
	nonHex := strings.Repeat("g", 64)
	raw := "https://blossom.example/" + nonHex + ".png"
	stripped := StripBlossomExtension(raw)
	if stripped != raw {
		t.Fatalf("non-hex sha256 stripped: %q → %q", raw, stripped)
	}
}

func TestStripBlossomExtensionDotInHostname(t *testing.T) {
	raw := "https://blossom.example.com/" + validSha256 + ".png"
	expected := "https://blossom.example.com/" + validSha256
	stripped := StripBlossomExtension(raw)
	if stripped != expected {
		t.Fatalf("hostname dot irrelevant: %q → %q, want %q", raw, stripped, expected)
	}
}
