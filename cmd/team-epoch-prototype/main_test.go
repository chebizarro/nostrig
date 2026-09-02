package main

import "testing"

// TestPrototypeProvesFutureEpochExclusion runs the same proof `go run
// ./cmd/team-epoch-prototype` runs, so the claim is checked by the ordinary
// test gate rather than only by a command someone remembers to invoke.
func TestPrototypeProvesFutureEpochExclusion(t *testing.T) {
	if err := run(); err != nil {
		t.Fatalf("epoch exclusion proof failed: %v", err)
	}
}
