package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Notifications are native-only, for the same reason saved views, cycles, and
// projects are. Beads 1.0.3 has no notification vocabulary -- no command, no
// flag, and no interchange field names an inbox, a delivery, a mute, a snooze,
// or a notification preference -- so there is nothing to be compatible with,
// and a shim would invent a mapping no Beads corpus could round-trip.
//
// It matters more here than elsewhere. An inbox entry is derived from signed
// state and addressed to one principal; a bd command that appeared to read one
// would be reading whatever a local database happened to hold, under a name
// that promises otherwise.
//
// This is a rule rather than a review note because the shim is assembled from a
// command table: adding a notification command there would expose it silently,
// and the compatibility corpus would keep passing because it never asks.
func TestBDShimExposesNoNotificationSurface(t *testing.T) {
	root, _ := newRootCmd()
	forbidden := []string{
		"inbox", "notify", "notification", "notifications",
		"notify-prefs", "snooze", "dismiss", "mute", "unmute", "unread",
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
