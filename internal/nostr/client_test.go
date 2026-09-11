package nostr

import (
	"context"
	"encoding/binary"
	"errors"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

func TestFetchManyReturnsPartialFetchErrorOnInternalTimeout(t *testing.T) {
	client := &Client{
		pool:         gonostr.NewPool(),
		queryTimeout: time.Millisecond,
		fetchRelay: func(ctx context.Context, relay string, filter gonostr.Filter) ([]gonostr.Event, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	events, err := client.FetchMany(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}})
	if len(events) != 0 {
		t.Fatalf("expected no events, got %d", len(events))
	}
	if !IsPartialFetch(err) {
		t.Fatalf("expected partial fetch error, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded cause, got %v", err)
	}
}

func TestFetchManyDeduplicatesEventsAcrossFilters(t *testing.T) {
	shared := gonostr.Event{ID: mustID(1)}
	client := &Client{
		pool: gonostr.NewPool(),
		fetchRelay: func(ctx context.Context, relay string, filter gonostr.Filter) ([]gonostr.Event, error) {
			return []gonostr.Event{shared, shared}, nil
		},
	}
	events, err := client.FetchMany(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}, {Kinds: []gonostr.Kind{2}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected deduped single event, got %d", len(events))
	}
}

func TestFetchManyPaginatedReturnsMoreThanFiveHundredEvents(t *testing.T) {
	events := make([]gonostr.Event, 1201)
	for i := range events {
		events[i] = gonostr.Event{ID: numberedID(i + 1), Kind: 1, CreatedAt: gonostr.Timestamp(10_000 - i)}
	}
	client := paginatedTestClient(events)

	filter := gonostr.Filter{Kinds: []gonostr.Kind{1}, Limit: 500}
	got, err := client.FetchManyPaginated(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{filter}, PaginationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(events) {
		t.Fatalf("events=%d, want %d", len(got), len(events))
	}
	if filter.Limit != 500 || filter.Until != 0 || filter.Since != 0 {
		t.Fatalf("caller filter was mutated: %#v", filter)
	}
}

func TestFetchManyPaginatedReturnsExplicitTimestampTruncation(t *testing.T) {
	events := make([]gonostr.Event, 501)
	for i := range events {
		events[i] = gonostr.Event{ID: numberedID(i + 1), Kind: 1, CreatedAt: 42}
	}
	client := paginatedTestClient(events)
	_, err := client.FetchManyPaginated(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}}, PaginationOptions{PageSize: 500})
	if !IsQueryTruncated(err) {
		t.Fatalf("expected explicit truncation, got %v", err)
	}
	var truncated *QueryTruncatedError
	if !errors.As(err, &truncated) || truncated.Reason != TruncatedAtTimestampBoundary {
		t.Fatalf("unexpected truncation: %#v", truncated)
	}
}

func TestFetchManyPaginatedEnforcesSafetyBounds(t *testing.T) {
	events := make([]gonostr.Event, 700)
	for i := range events {
		events[i] = gonostr.Event{ID: numberedID(i + 1), Kind: 1, CreatedAt: gonostr.Timestamp(10_000 - i)}
	}
	client := paginatedTestClient(events)
	_, err := client.FetchManyPaginated(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}}, PaginationOptions{PageSize: 500, MaxEvents: 600})
	var truncated *QueryTruncatedError
	if !errors.As(err, &truncated) || truncated.Reason != TruncatedByEventLimit {
		t.Fatalf("expected event-limit truncation, got %v", err)
	}

	_, err = client.FetchManyPaginated(context.Background(), []string{"wss://relay.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}}, PaginationOptions{PageSize: 500, MaxPages: 1})
	if !errors.As(err, &truncated) || truncated.Reason != TruncatedByPageLimit {
		t.Fatalf("expected page-limit truncation, got %v", err)
	}
}

func TestFetchManyPaginatedDeduplicatesAcrossRelays(t *testing.T) {
	events := []gonostr.Event{
		{ID: numberedID(1), Kind: 1, CreatedAt: 3},
		{ID: numberedID(2), Kind: 1, CreatedAt: 2},
		{ID: numberedID(3), Kind: 1, CreatedAt: 1},
	}
	client := paginatedTestClient(events)
	got, err := client.FetchManyPaginated(context.Background(), []string{"wss://one.example", "wss://two.example"}, []gonostr.Filter{{Kinds: []gonostr.Kind{1}}}, PaginationOptions{PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(events) {
		t.Fatalf("events=%d, want %d", len(got), len(events))
	}
}

func paginatedTestClient(events []gonostr.Event) *Client {
	pool := gonostr.NewPool()
	return &Client{
		pool: pool,
		fetchRelay: func(ctx context.Context, relay string, filter gonostr.Filter) ([]gonostr.Event, error) {
			matches := make([]gonostr.Event, 0, len(events))
			for _, ev := range events {
				if ev.Kind != 1 {
					continue
				}
				if filter.Since != 0 && ev.CreatedAt < filter.Since {
					continue
				}
				if filter.Until != 0 && ev.CreatedAt > filter.Until {
					continue
				}
				matches = append(matches, ev)
			}
			sort.Slice(matches, func(i, j int) bool {
				if matches[i].CreatedAt != matches[j].CreatedAt {
					return matches[i].CreatedAt > matches[j].CreatedAt
				}
				return matches[i].ID.Hex() > matches[j].ID.Hex()
			})
			if filter.Limit > 0 && len(matches) > filter.Limit {
				matches = matches[:filter.Limit]
			}
			return matches, nil
		},
	}
}

func numberedID(n int) gonostr.ID {
	var id gonostr.ID
	binary.BigEndian.PutUint64(id[24:], uint64(n))
	return id
}

// TestAuthHandlerSignsAndSubscriptionProceedsAfterAUTH proves that when a
// relay challenges with auth-required, the pool's AuthRequiredHandler signs a
// kind-22242 event carrying the relay's challenge and the relay URL, and the
// subscription is retried successfully.
func TestAuthHandlerSignsAndSubscriptionProceedsAfterAUTH(t *testing.T) {
	secret := gonostr.Generate()
	event := fakerelay.SignedEvent(t, secret, gonostr.Event{Kind: 1, Content: "authed"})
	relay := fakerelay.Start(t, fakerelay.Script{
		Events:             []gonostr.Event{event},
		AuthChallengeCount: 1,
	})
	client := NewClient()
	signer, err := NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatalf("create signer: %v", err)
	}
	client.WithSigner(signer)

	events, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	if err != nil {
		t.Fatalf("err=%v, want a successful fetch after AUTH", err)
	}
	if len(events) != 1 {
		t.Fatalf("events=%d, want the one event the relay held", len(events))
	}

	authEvents := relay.AuthEvents()
	if len(authEvents) != 1 {
		t.Fatalf("auth events=%d, want exactly one kind-22242 event", len(authEvents))
	}
	authEvent := authEvents[0]
	if authEvent.Kind != gonostr.KindClientAuthentication {
		t.Fatalf("auth kind=%d, want %d", authEvent.Kind, gonostr.KindClientAuthentication)
	}
	if relayTag := authEvent.Tags.Find("relay"); relayTag == nil || relayTag[1] == "" {
		t.Fatalf("auth event missing relay tag: %v", authEvent.Tags)
	}
	if challengeTag := authEvent.Tags.Find("challenge"); challengeTag == nil || challengeTag[1] == "" {
		t.Fatalf("auth event missing challenge tag: %v", authEvent.Tags)
	}
}

// TestSignerlessFetchDoesNotRetryAfterAuthRequired proves the fallback: with no
// signer attached the client must not hang and must not loop forever. The
// auth-required CLOSED is reported as an ordinary closed-subscription failure.
func TestSignerlessFetchDoesNotRetryAfterAuthRequired(t *testing.T) {
	relay := fakerelay.Start(t, fakerelay.Script{AuthChallengeCount: 1})
	client := NewClient()

	_, err := client.Fetch(context.Background(), []string{relay.URL()}, gonostr.Filter{Kinds: []gonostr.Kind{1}})
	var failure *RelayQueryFailure
	if !errors.As(err, &failure) || failure.Stage != RelayStageClosed {
		t.Fatalf("err=%v, want a closed-subscription failure without a signer", err)
	}
	if len(relay.AuthEvents()) != 0 {
		t.Fatal("a signerless client must not send an AUTH event")
	}
}

func mustID(n byte) gonostr.ID {
	var id gonostr.ID
	id[31] = n
	return id
}
