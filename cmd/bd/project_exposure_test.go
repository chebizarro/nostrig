package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Projects are native-only. Beads 1.0.3 has no project vocabulary — no command,
// no flag, no interchange field names one — so there is nothing to be
// compatible with, and a shim would invent a mapping no Beads corpus could
// round-trip.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding a project command there would expose it silently, and
// the compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoProjectSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{"project", "initiative", "milestone", "roadmap"}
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
