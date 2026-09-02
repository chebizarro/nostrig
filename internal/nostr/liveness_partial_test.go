//go:build !race

package nostr

import (
	"context"
	"errors"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// A relay that delivers part of a result set and then disappears has proven
// nothing about the rest of it, so the events that did arrive come back
// alongside the failure rather than as the whole story. The indexer depends on
// exactly this: it ingests what arrived and then records the incomplete
// evidence, so partial delivery must survive the error.
//
// This case is excluded from the race build. When a connection dies while an
// event dispatch is in flight, fiatjaf.com/nostr closes the subscription's
// event channel (relay.go, PrepareSubscription) from the connection's own
// goroutine while Subscription.dispatchEvent may still be sending on it, with
// no happens-before edge between the two. That is an upstream data race in the
// dependency, not in this package, and the scenario here is the one that
// reaches it deterministically. The classification of a mid-stream death is
// proved under the race build by
// TestFetchReportsAStreamThatDiesBeforeEndOfStoredEvents.
func TestFetchKeepsThePartialDeliveryOfAStreamThatDied(t *testing.T) {
	secret := gonostr.Generate()
	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: 1, Content: "partial"})
	relay := fakerelay.Start(t, fakerelay.Script{
		Events:                 []gonostr.Event{event},
		Behavior:               fakerelay.BehaviorDropBeforeEOSE,
		PauseBeforeTermination: 250 * time.Millisecond,
	})
	client := NewClient()
	events, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	var unreachable *RelayUnreachableError
	if !errors.As(err, &unreachable) {
		t.Fatalf("err=%v, want a relay-unreachable error", err)
	}
	if len(events) != 1 {
		t.Fatalf("events=%d, want the one event that did arrive", len(events))
	}
}
