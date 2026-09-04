package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Intake and triage are native-only, for the same reason notifications, saved
// views, cycles, and projects are. Beads 1.0.3 has no intake vocabulary -- no
// command, no flag, and no interchange field names a request, a submission, a
// triage state, an SLA, or a quarantine -- so there is nothing to be compatible
// with, and a shim would invent a mapping no Beads corpus could round-trip.
//
// It matters more here than almost anywhere else, because intake is the one
// family a non-writer may author. A bd command that appeared to submit a
// request would be writing to whatever local database happened to be open,
// under a name that promises a signed statement somebody outside the writer
// list could point at. A bd command that appeared to triage one would be worse:
// it would show a decision with no actor, no signed instant, and no audit
// trail, which is precisely the evidence triage exists to produce.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding an intake command there would expose it silently, and
// the compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoIntakeSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{
		"intake", "intakes", "intake-request", "triage", "submission", "submit",
		"accept", "decline", "withdraw", "quarantine", "sla", "requester", "route",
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
