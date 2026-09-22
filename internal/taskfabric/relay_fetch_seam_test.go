package taskfabric

import (
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// serveCanonicalRelay starts an in-process relay that serves the given
// already-signed canonical-state and queue-collection events, returning its
// ws:// URL. Wiring a RelayLedger's Relays at it lets a preparation test drive
// the real fetch, interchange reader, and validation path the coordinator uses
// in production, rather than substituting the fetch with a test-only seam.
func serveCanonicalRelay(t testing.TB, events ...*gonostr.Event) string {
	t.Helper()
	script := fakerelay.Script{}
	for _, ev := range events {
		if ev != nil {
			script.Events = append(script.Events, *ev)
		}
	}
	return fakerelay.Start(t, script).URL()
}
