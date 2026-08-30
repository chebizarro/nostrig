package envutil

import (
	"bytes"
	"strings"
	"testing"
)

func TestLookupPrefersCanonicalValue(t *testing.T) {
	t.Setenv("MANIFEST_TEST_CANONICAL", "canonical")
	t.Setenv("NOSTRIG_TEST_CANONICAL", "legacy")

	if got := Get("MANIFEST_TEST_CANONICAL"); got != "canonical" {
		t.Fatalf("Get() = %q, want canonical", got)
	}
}

func TestLookupFallsBackToLegacyValue(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_FALLBACK", "legacy")

	if got := Get("MANIFEST_TEST_FALLBACK"); got != "legacy" {
		t.Fatalf("Get() = %q, want legacy", got)
	}
}

func TestLookupWarnsOnceForLegacyKey(t *testing.T) {
	var warnings bytes.Buffer
	previousWriter := warningWriter
	warningWriter = &warnings
	t.Cleanup(func() { warningWriter = previousWriter })
	t.Setenv("NOSTRIG_TEST_WARN_ONCE", "legacy")

	Get("MANIFEST_TEST_WARN_ONCE")
	Get("MANIFEST_TEST_WARN_ONCE")
	if got := strings.Count(warnings.String(), "NOSTRIG_TEST_WARN_ONCE is deprecated"); got != 1 {
		t.Fatalf("warning count = %d, want 1; output=%q", got, warnings.String())
	}
}

func TestLookupDoesNotAliasUnrelatedKeys(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_UNRELATED", "legacy")

	if got := Get("OTHER_TEST_UNRELATED"); got != "" {
		t.Fatalf("Get() = %q, want empty", got)
	}
}
