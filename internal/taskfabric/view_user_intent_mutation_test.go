package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubViewIntentState struct {
	record indexstore.ViewUserIntentRecord
	found  bool
	err    error
	list   []indexstore.ViewUserIntentRecord
}

func (s *stubViewIntentState) LoadViewUserIntent(context.Context, indexstore.ViewUserIntentKey) (indexstore.ViewUserIntentRecord, bool, error) {
	return s.record, s.found, s.err
}

func (s *stubViewIntentState) ListViewUserIntents(context.Context, indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error) {
	return s.list, s.err
}

func (f *savedViewFixture) intent(t *testing.T, action protocol.ViewIntentAction, previous string, favorite bool, subscription *protocol.ViewSubscriptionV1) protocol.ViewUserIntentV1 {
	t.Helper()
	view := f.view(t, f.owner, protocol.ViewScopePersonal, "my-work", "")
	intentID, err := protocol.ViewUserIntentID(view.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: f.repository, Owner: f.owner,
		ViewCoordinate: view.ViewCoordinate, IntentID: intentID, Action: action,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Favorite: favorite, Subscription: subscription,
	}
}

func (f *savedViewFixture) signIntent(t *testing.T, payload protocol.ViewUserIntentV1, key gonostr.SecretKey, at time.Time) gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildViewUserIntentEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return *event
}

func (f *savedViewFixture) projectIntent(t *testing.T, state *stubViewIntentState, payload protocol.ViewUserIntentV1, event gonostr.Event) {
	t.Helper()
	record, err := indexstore.CanonicalViewUserIntentRecord(indexstore.ViewUserIntentRecord{
		Key: indexstore.ViewUserIntentKey{
			Repository: f.repository, Owner: payload.Owner, IntentID: payload.IntentID,
		},
		ProjectionGeneration: "gen-1", Intent: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	state.record, state.found = record, true
}

func subscriptionFor(owner, viewEvent string, enabled bool) *protocol.ViewSubscriptionV1 {
	return &protocol.ViewSubscriptionV1{
		Enabled:     enabled,
		Target:      protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetPrincipal, Principal: owner},
		ViewEventID: viewEvent,
	}
}

// The intent entity is complete state, so a successor that omitted the half its
// action is not about would clear it. The service refuses instead of quietly
// preserving it, because preserving it would mean publishing bytes the caller
// never signed.
func TestViewIntentSuccessorMustRestateTheOtherHalf(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	state := &stubViewIntentState{}
	preparer := &ViewUserIntentMutationPreparer{State: state}
	viewEvent := strings.Repeat("d", 64)

	// The projected state: favorited and subscribed.
	current := f.intent(t, protocol.ViewIntentSubscribe, "", true, subscriptionFor(f.owner, viewEvent, true))
	currentEvent := f.signIntent(t, current, f.ownerKey, f.at)
	f.projectIntent(t, state, current, currentEvent)

	request := func(payload protocol.ViewUserIntentV1, at time.Time) ViewUserIntentPublishRequest {
		event := f.signIntent(t, payload, f.ownerKey, at)
		return ViewUserIntentPublishRequest{
			Repository: f.repository, ExpectedEventID: currentEvent.ID.Hex(), SignedEntity: event,
			CommandID: strings.Repeat("a", 64), CommandSigner: f.owner,
		}
	}
	var conflict *ConflictError

	// An unfavorite that forgot the subscription would silently unsubscribe.
	dropped := f.intent(t, protocol.ViewIntentUnfavorite, currentEvent.ID.Hex(), false, nil)
	_, err := preparer.PrepareViewUserIntent(ctx, request(dropped, f.at.Add(time.Minute)))
	if !errors.As(err, &conflict) || conflict.Reason != ViewIntentConflictSubscriptionChanged {
		t.Fatalf("dropped subscription = %v", err)
	}

	// Restating it is accepted.
	restated := f.intent(t, protocol.ViewIntentUnfavorite, currentEvent.ID.Hex(), false, subscriptionFor(f.owner, viewEvent, true))
	if _, err := preparer.PrepareViewUserIntent(ctx, request(restated, f.at.Add(time.Minute))); err != nil {
		t.Fatalf("a restated successor was refused: %v", err)
	}

	// An unsubscribe that flipped the favorite is refused from the other side.
	flipped := f.intent(t, protocol.ViewIntentUnsubscribe, currentEvent.ID.Hex(), false, subscriptionFor(f.owner, viewEvent, false))
	_, err = preparer.PrepareViewUserIntent(ctx, request(flipped, f.at.Add(2*time.Minute)))
	if !errors.As(err, &conflict) || conflict.Reason != ViewIntentConflictFavoriteChanged {
		t.Fatalf("flipped favorite = %v", err)
	}
	kept := f.intent(t, protocol.ViewIntentUnsubscribe, currentEvent.ID.Hex(), true, subscriptionFor(f.owner, viewEvent, false))
	if _, err := preparer.PrepareViewUserIntent(ctx, request(kept, f.at.Add(2*time.Minute))); err != nil {
		t.Fatalf("a withdrawal that kept the favorite was refused: %v", err)
	}
}

// Withdrawing an intent nobody ever stated is refused: an unsubscribe with no
// predecessor is a statement about something that never happened.
func TestViewIntentWithdrawalRequiresAPredecessor(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	state := &stubViewIntentState{}
	preparer := &ViewUserIntentMutationPreparer{State: state}

	payload := f.intent(t, protocol.ViewIntentUnfavorite, "", false, nil)
	// The protocol already refuses a root withdrawal, so this is refused before
	// any state is consulted at all.
	if _, err := protocol.CanonicalViewUserIntentV1(payload); err == nil {
		t.Fatal("the contract admitted a root unfavorite")
	}

	// With a predecessor named but nothing projected, the service reports the
	// absence rather than inventing one.
	withPredecessor := f.intent(t, protocol.ViewIntentUnsubscribe, strings.Repeat("9", 64), false,
		subscriptionFor(f.owner, strings.Repeat("d", 64), false))
	event := f.signIntent(t, withPredecessor, f.ownerKey, f.at)
	var conflict *ConflictError
	_, err := preparer.PrepareViewUserIntent(ctx, ViewUserIntentPublishRequest{
		Repository: f.repository, ExpectedEventID: strings.Repeat("9", 64), SignedEntity: event,
		CommandID: strings.Repeat("a", 64), CommandSigner: f.owner,
	})
	if !errors.As(err, &conflict) || conflict.Reason != ViewIntentConflictAbsent {
		t.Fatalf("withdrawal with nothing projected = %v", err)
	}
}

// One owner's intent is held by one signer's root. A second signer publishing
// for the same owner is a conflict rather than a second intent.
func TestViewIntentIdentityConflictIsReported(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	state := &stubViewIntentState{}
	preparer := &ViewUserIntentMutationPreparer{State: state}
	viewEvent := strings.Repeat("d", 64)

	current := f.intent(t, protocol.ViewIntentSubscribe, "", false, subscriptionFor(f.owner, viewEvent, true))
	currentEvent := f.signIntent(t, current, f.ownerKey, f.at)
	f.projectIntent(t, state, current, currentEvent)

	successor := f.intent(t, protocol.ViewIntentUnsubscribe, currentEvent.ID.Hex(), false, subscriptionFor(f.owner, viewEvent, false))
	foreign := f.signIntent(t, successor, f.otherKey, f.at.Add(time.Minute))
	var conflict *ConflictError
	_, err := preparer.PrepareViewUserIntent(ctx, ViewUserIntentPublishRequest{
		Repository: f.repository, ExpectedEventID: currentEvent.ID.Hex(), SignedEntity: foreign,
		CommandID: strings.Repeat("a", 64), CommandSigner: foreign.PubKey.Hex(),
	})
	if !errors.As(err, &conflict) || conflict.Reason != ViewIntentConflictIdentityConflict {
		t.Fatalf("foreign signer = %v", err)
	}
}
