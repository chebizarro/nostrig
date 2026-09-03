package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Templates and recurrence are native-only, for the same reason intake,
// notifications, saved views, cycles, and projects are. Beads 1.0.3 has no
// template vocabulary -- no command, no flag, and no interchange field names a
// template, a form definition, a recurrence rule, or an occurrence -- so there
// is nothing to be compatible with, and a shim would invent a mapping no Beads
// corpus could round-trip.
//
// It matters here for two reasons beyond surface hygiene. A `bd` flag that
// appeared to create from a template would have to resolve a template revision
// the local database cannot hold, and would either fail or, worse, silently
// create an ordinary task while the caller believed provenance had been
// recorded. And a `bd` command that appeared to run recurrence would publish
// signed creates from a shim whose entire premise is that it does not sign
// anything.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding a template flag there would expose it silently, and the
// compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoTemplateOrRecurrenceSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{
		"template", "templates", "template-id", "template-ref", "template-event-id",
		"recurrence", "recurring", "recur", "occurrence", "schedule", "cron",
		"form", "forms", "prefill",
	}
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
