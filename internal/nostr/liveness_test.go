package nostr

import (
	"context"
	"errors"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// A relay nothing is listening on must not be able to answer a query. The
// failure mode this guards is the one that matters: an outage that reads as an
// empty history.
func TestFetchAgainstAClosedPortIsNotAnEmptyResult(t *testing.T) {
	client := NewClient()
	events, err := client.Fetch(context.Background(), []string{fakerelay.ClosedPortURL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	if len(events) != 0 {
		t.Fatalf("events=%d, want none", len(events))
	}
	var unreachable *RelayUnreachableError
	if !errors.As(err, &unreachable) {
		t.Fatalf("err=%v, want a relay-unreachable error", err)
	}
	if !unreachable.NeverConnected() {
		t.Fatalf("failures=%v, want every one of them to be a connection failure", unreachable.Failures)
	}
	if !IsRelayUnreachable(err) {
		t.Fatalf("IsRelayUnreachable(%v) = false", err)
	}
}

// The control: a relay that is genuinely reachable and genuinely holds nothing
// answers the query. Zero events with an acknowledgement is a real answer, and
// treating it as a failure would make every empty repository unreadable.
func TestFetchAgainstAReachableEmptyRelayIsAnAnswer(t *testing.T) {
	relay := fakerelay.Start(t, fakerelay.Script{})
	client := NewClient()
	events, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	if err != nil {
		t.Fatalf("err=%v, want an answered query", err)
	}
	if len(events) != 0 {
		t.Fatalf("events=%d, want none", len(events))
	}
	if relay.Requests() == 0 {
		t.Fatal("the relay was never asked anything")
	}
}

// A relay that accepts a subscription and then disappears has proven nothing
// about what it holds. That is a different fact from a relay that was never
// reached, and the failure says which, because the two open different gaps.
func TestFetchReportsAStreamThatDiesBeforeEndOfStoredEvents(t *testing.T) {
	relay := fakerelay.Start(t, fakerelay.Script{Behavior: fakerelay.BehaviorDropBeforeEOSE})
	client := NewClient()
	events, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	var unreachable *RelayUnreachableError
	if !errors.As(err, &unreachable) {
		t.Fatalf("err=%v, want a relay-unreachable error", err)
	}
	if unreachable.NeverConnected() {
		t.Fatal("a stream that died mid-flight is not the same fact as a relay that was never reached")
	}
	if len(events) != 0 {
		t.Fatalf("events=%d, want none", len(events))
	}
}

// A relay that refuses the subscription outright says why, and that is still
// not an answer to the query.
func TestFetchReportsAClosedSubscription(t *testing.T) {
	relay := fakerelay.Start(t, fakerelay.Script{Behavior: fakerelay.BehaviorClosed, CloseReason: "error: no"})
	client := NewClient()
	_, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	var failure *RelayQueryFailure
	if !errors.As(err, &failure) || failure.Stage != RelayStageClosed {
		t.Fatalf("err=%v, want a closed-subscription failure", err)
	}
}

// One reachable relay is enough to answer a query: an unreachable second relay
// degrades the breadth of the read, not its honesty.
func TestFetchIsAnsweredWhenOneRelayOfTwoIsReachable(t *testing.T) {
	secret := gonostr.Generate()
	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: 1, Content: "held"})
	relay := fakerelay.Start(t, fakerelay.Script{Events: []gonostr.Event{event}})
	client := NewClient()
	events, err := client.Fetch(context.Background(), []string{fakerelay.ClosedPortURL(), relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	if err != nil {
		t.Fatalf("err=%v, want the reachable relay to answer", err)
	}
	if len(events) != 1 {
		t.Fatalf("events=%d, want the one event the reachable relay held", len(events))
	}
}

// The fabricated end-of-stored-events go-nostr dispatches on a timer must not
// be able to stand in for a relay's acknowledgement.
func TestFetchDoesNotAcceptAFabricatedEndOfStoredEvents(t *testing.T) {
	relay := fakerelay.Start(t, fakerelay.Script{Behavior: fakerelay.BehaviorSilent})
	client := &Client{pool: gonostr.NewPool(), queryTimeout: 2 * time.Second}
	start := time.Now()
	_, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	if !IsPartialFetch(err) {
		t.Fatalf("err=%v, want a partial-fetch error from the caller's own deadline", err)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("returned after %s: something other than the deadline ended the wait", elapsed)
	}
}

// Pagination rests on the same proof: a traversal no relay answered is not a
// completed traversal.
func TestPaginatedFetchAgainstAClosedPortFailsClosed(t *testing.T) {
	client := NewClient()
	events, err := client.FetchManyPaginated(context.Background(), []string{fakerelay.ClosedPortURL()},
		[]gonostr.Filter{{Kinds: []gonostr.Kind{1}}}, PaginationOptions{})
	if len(events) != 0 || !IsRelayUnreachable(err) {
		t.Fatalf("events=%d err=%v, want a relay-unreachable error", len(events), err)
	}
}
