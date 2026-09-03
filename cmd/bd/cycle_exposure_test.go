package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Cycles are native-only, for the same reason projects are. Beads 1.0.3 has no
// cycle vocabulary — no command, no flag, no interchange field names a timebox,
// a sequence, a cooldown, or a rollover policy — so there is nothing to be
// compatible with, and a shim would invent a mapping no Beads corpus could
// round-trip.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding a cycle command there would expose it silently, and the
// compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoCycleSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{"cycle", "sprint", "timebox", "velocity", "rollover"}
	var walk func(prefix string, command *cobra.Command)
	walk = func(prefix string, command *cobra.Command) {
		name := command.Name()
		for _, term := range forbidden {
			if name == term {
				t.Fatalf("the bd shim exposes the %q command under %q", name, strings.TrimSpace(prefix))
			}
		}
		for _, child := range command.Commands() {
			walk(prefix+" "+name, child)
		}
	}
	walk("", root)
}
