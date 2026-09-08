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
// This case doubles as the canary for the vendored dependency fork, and that is
// why it runs under the race build rather than being excluded from it.
//
// When a connection dies while an event dispatch is in flight, stock
// fiatjaf.com/nostr closes the subscription's event channel (relay.go,
// PrepareSubscription) from the connection's own goroutine while
// Subscription.dispatchEvent may still be sending on it, with no happens-before
// edge between the two. This scenario is the one that reaches that window
// deterministically, so for a long time it carried a //go:build !race tag and
// the race target simply never ran it.
//
// third_party/fiatjaf.com/nostr closes the window by taking, in dispatchEvent,
// the same sub.mu the closer already holds. With that fork in place this test is
// clean under -race, so the exclusion is gone and the test now guards the fork:
// if the replace directive in go.mod is ever dropped, or the patch is lost when
// the fork is re-synced against a newer upstream, this test starts reporting a
// data race and `make check` goes red. That is the intended alarm. Read
// docs/designs/gonostr-subscription-race.md before silencing it -- re-adding a
// build tag here would hide exactly the regression it exists to catch.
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
