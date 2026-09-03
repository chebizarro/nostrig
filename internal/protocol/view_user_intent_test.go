package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func (f savedViewFixture) intentPayload() ViewUserIntentV1 {
	intentID, err := ViewUserIntentID(f.teamView)
	if err != nil {
		panic(err)
	}
	return ViewUserIntentV1{
		Schema:         SchemaViewUserIntentV1,
		Repository:     f.repository,
		Owner:          f.owner,
		ViewCoordinate: f.teamView,
		IntentID:       intentID,
		Action:         ViewIntentFavorite,
		Policy:         f.policy,
		PolicyEventID:  f.policyEvent,
		Favorite:       true,
	}
}

func (f savedViewFixture) subscriptionPayload() ViewUserIntentV1 {
	payload := f.intentPayload()
	payload.Action = ViewIntentSubscribe
	payload.Favorite = false
	payload.Subscription = &ViewSubscriptionV1{
		Enabled:     true,
		Target:      ViewSubscriptionTargetV1{Type: ViewTargetPrincipal, Principal: f.owner},
		ViewEventID: strings.Repeat("d", 64),
	}
	return payload
}

// A favorite is one principal's own state about somebody else's view. Keying it
// by owner is what keeps marking a favorite from being a rewrite of a shared
// view -- the failure mode a favorite field inside the view would have.
func TestViewUserIntentIsOwnerKeyedAndDeterministic(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.intentPayload()
	if err := ValidateViewUserIntent(payload); err != nil {
		t.Fatalf("a valid intent was rejected: %v", err)
	}
	entity, err := BuildViewUserIntentEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Scope != f.repository {
		t.Fatalf("intent anchored at %q, not the repository", entity.Scope)
	}
	decoded, err := DecodeViewUserIntent(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, payload) {
		t.Fatal("intent did not round-trip")
	}
	event := tpEntityEvent(t, entity, f.owner)
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("a valid intent event was rejected: %v", err)
	}
	untyped := entity
	untyped.Data = json.RawMessage(`{"anything":true}`)
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, untyped, f.owner)); err == nil {
		t.Fatal("an untyped intent payload was accepted")
	}

	// Two clients that both decide to favorite one view must produce one
	// identity, or a service would hold two intents and honour whichever it
	// read last.
	again, err := ViewUserIntentID(f.teamView)
	if err != nil {
		t.Fatal(err)
	}
	if again != payload.IntentID {
		t.Fatal("the intent identity is not a function of the view coordinate")
	}
	other, err := ViewUserIntentID(f.personal)
	if err != nil {
		t.Fatal(err)
	}
	if other == payload.IntentID {
		t.Fatal("two views share an intent identity")
	}

	owner, repository, intentID, err := ParseViewUserIntentCoordinate(mustIntentCoordinate(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if owner != f.owner || repository != f.repository || intentID != payload.IntentID {
		t.Fatal("an intent coordinate did not decompose to its own identity")
	}
}

func mustIntentCoordinate(t *testing.T, f savedViewFixture) string {
	t.Helper()
	intentID, err := ViewUserIntentID(f.teamView)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := ViewUserIntentCoordinate(f.owner, f.repository, intentID)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

// A subscription target is a reference and nothing else. The schema is closed,
// so there is no field a URL, a webhook, or a token could be written into --
// and a principal target is always the owner, so nobody subscribes anybody else.
func TestViewSubscriptionTargetsAreBoundedReferences(t *testing.T) {
	f := newSavedViewFixture(t)
	if err := ValidateViewUserIntent(f.subscriptionPayload()); err != nil {
		t.Fatalf("a valid principal subscription was rejected: %v", err)
	}
	slack := f.subscriptionPayload()
	slack.Subscription.Target = ViewSubscriptionTargetV1{Type: ViewTargetSlackChannel, ChannelRef: "fleet/alerts"}
	if err := ValidateViewUserIntent(slack); err != nil {
		t.Fatalf("a valid slack subscription was rejected: %v", err)
	}

	cases := map[string]func(*ViewUserIntentV1){
		"unknown schema":  func(v *ViewUserIntentV1) { v.Schema = "manifest.view-user-intent.v2" },
		"unknown action":  func(v *ViewUserIntentV1) { v.Action = "mute" },
		"foreign owner":   func(v *ViewUserIntentV1) { v.Subscription.Target.Principal = f.other },
		"digest mismatch": func(v *ViewUserIntentV1) { v.IntentID = strings.Repeat("f", 64) },
		"cross-repository view": func(v *ViewUserIntentV1) {
			v.Repository = f.otherRepo
		},
		"unpinned view revision": func(v *ViewUserIntentV1) { v.Subscription.ViewEventID = "" },
		"unknown target type":    func(v *ViewUserIntentV1) { v.Subscription.Target.Type = "email" },
		"principal target carrying a channel": func(v *ViewUserIntentV1) {
			v.Subscription.Target.ChannelRef = "fleet"
		},
		"slack target carrying a principal": func(v *ViewUserIntentV1) {
			v.Subscription.Target = ViewSubscriptionTargetV1{Type: ViewTargetSlackChannel, ChannelRef: "fleet", Principal: f.owner}
		},
		"slack channel that is a url": func(v *ViewUserIntentV1) {
			v.Subscription.Target = ViewSubscriptionTargetV1{Type: ViewTargetSlackChannel, ChannelRef: "https://hooks.example/x"}
		},
		"slack channel with whitespace": func(v *ViewUserIntentV1) {
			v.Subscription.Target = ViewSubscriptionTargetV1{Type: ViewTargetSlackChannel, ChannelRef: "fleet alerts"}
		},
		"oversized slack channel": func(v *ViewUserIntentV1) {
			v.Subscription.Target = ViewSubscriptionTargetV1{Type: ViewTargetSlackChannel, ChannelRef: strings.Repeat("c", MaxViewChannelRefBytes+1)}
		},
		"subscribe with a disabled subscription": func(v *ViewUserIntentV1) { v.Subscription.Enabled = false },
		"subscribe with no subscription":         func(v *ViewUserIntentV1) { v.Subscription = nil },
		"root unsubscribe": func(v *ViewUserIntentV1) {
			v.Action = ViewIntentUnsubscribe
			v.Subscription.Enabled = false
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.subscriptionPayload()
			subscription := *payload.Subscription
			payload.Subscription = &subscription
			mutate(&payload)
			if _, err := CanonicalViewUserIntentV1(payload); err == nil {
				t.Fatal("a malformed intent was accepted")
			}
		})
	}
}

// Turning something off is a statement about something that was on, so an
// unfavorite or an unsubscribe always succeeds a revision; and every revision
// carries the whole state, so flipping one half never silently clears the other.
func TestViewUserIntentTransitionsCarryWholeState(t *testing.T) {
	f := newSavedViewFixture(t)
	previous := f.intentPayload()

	off := f.intentPayload()
	off.Action = ViewIntentUnfavorite
	off.Favorite = false
	off.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateViewUserIntent(off); err != nil {
		t.Fatalf("an unfavorite successor was rejected: %v", err)
	}
	if err := ValidateViewUserIntentSuccession(previous, off); err != nil {
		t.Fatalf("unfavoriting was refused: %v", err)
	}

	rootOff := f.intentPayload()
	rootOff.Action = ViewIntentUnfavorite
	rootOff.Favorite = false
	if err := ValidateViewUserIntent(rootOff); err == nil {
		t.Fatal("an unfavorite with nothing to undo was accepted")
	}

	stillFavorite := f.intentPayload()
	stillFavorite.Action = ViewIntentSubscribe
	stillFavorite.PreviousEventID = strings.Repeat("d", 64)
	stillFavorite.Subscription = &ViewSubscriptionV1{
		Enabled:     true,
		Target:      ViewSubscriptionTargetV1{Type: ViewTargetPrincipal, Principal: f.owner},
		ViewEventID: strings.Repeat("e", 64),
	}
	if err := ValidateViewUserIntent(stillFavorite); err != nil {
		t.Fatalf("subscribing while staying favorited was rejected: %v", err)
	}
	if !stillFavorite.Favorite {
		t.Fatal("the fixture no longer proves the favorite half survives a subscribe")
	}

	foreign := off
	foreign.Owner = f.other
	if err := ValidateViewUserIntentSuccession(previous, foreign); err == nil {
		t.Fatal("an intent changed its owner")
	}
	rehomed := off
	rehomed.ViewCoordinate = f.personal
	if err := ValidateViewUserIntentSuccession(previous, rehomed); err == nil {
		t.Fatal("an intent changed the view it is about")
	}
}
