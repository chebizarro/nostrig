package blobretention

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func artifact(digest string, expiresAt *int64) protocol.TaskArtifact {
	return protocol.TaskArtifact{SHA256: digest, ExpiresAt: expiresAt}
}

func artifactPayload(t *testing.T, artifacts ...protocol.TaskArtifact) json.RawMessage {
	t.Helper()
	state := protocol.TaskStateV3{Patches: artifacts}
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// The citation extractor must find TaskArtifact at every depth, including the
// singular Transcript pointer and nested slices.
func TestCitedDigestsWalksAllSites(t *testing.T) {
	d1 := strings.Repeat("1", 64)
	d2 := strings.Repeat("2", 64)
	d3 := strings.Repeat("3", 64)
	state := protocol.TaskStateV3{
		Patches:  []protocol.TaskArtifact{artifact(d1, nil)},
		Evidence: []protocol.TaskArtifact{artifact(d2, nil)},
		AgentSessions: []protocol.TaskAgentSession{
			{Transcript: &protocol.TaskArtifact{SHA256: d3}},
		},
	}
	digests := CitedDigests(state)
	if len(digests) != 3 {
		t.Fatalf("found %d digests, want 3: %v", len(digests), digests)
	}
	seen := map[string]bool{}
	for _, d := range digests {
		seen[d] = true
	}
	for _, d := range []string{d1, d2, d3} {
		if !seen[d] {
			t.Fatalf("digest %q not found", d)
		}
	}
}

// Closure is the identity over direct citations today, and composes when a
// resolver returns transitive dependencies.
func TestClosure(t *testing.T) {
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	c := strings.Repeat("c", 64)
	resolve := map[string][]string{a: {b}, b: {c}}
	got := Closure([]string{a}, func(d string) []string { return resolve[d] })
	if len(got) != 3 {
		t.Fatalf("closure returned %d, want 3", len(got))
	}
	seen := map[string]bool{}
	for _, d := range got {
		seen[d] = true
	}
	for _, d := range []string{a, b, c} {
		if !seen[d] {
			t.Fatalf("digest %q missing from closure", d)
		}
	}
}
