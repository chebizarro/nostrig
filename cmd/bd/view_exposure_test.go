package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Saved views are native-only, for the same reason cycles and projects are.
// Beads 1.0.3 has no view vocabulary -- no command, no flag, no interchange
// field names a saved filter, a shared view, a subscription, or a favorite -- so
// there is nothing to be compatible with, and a shim would invent a mapping no
// Beads corpus could round-trip.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding a view command there would expose it silently, and the
// compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoSavedViewSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{"view", "views", "saved-view", "filter", "subscribe", "favorite"}
	var walk func(prefix string, command *cobra.Command)
	walk = func(prefix string, command *cobra.Command) {
		name := command.Name()
		for _, term := range forbidden {
			if name == term {
				t.Fatalf("the bd shim exposes the %q command under %q", name, strings.TrimSpace(prefix))
			}
		}
		command.Flags().VisitAll(func(f *pflag.Flag) {
			for _, term := range forbidden {
				if f.Name == term {
					t.Fatalf("the bd shim exposes a --%s flag under %q", f.Name, strings.TrimSpace(prefix+" "+name))
				}
			}
		})
		for _, child := range command.Commands() {
			walk(prefix+" "+name, child)
		}
	}
	walk("", root)
}
