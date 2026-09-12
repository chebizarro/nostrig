package notification

import (
	"testing"

	gonostr "fiatjaf.com/nostr"

	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestSealedNotificationInterestsFailClosedUntilOpenedAndKeepWireDigest(t *testing.T) {
	f := newFixture(t)
	var owner, coordinator gonostr.SecretKey
	owner[31], coordinator[31] = 81, 82
	plain := f.preferences(t, owner.Public().Hex(), func(payload *protocol.NotificationPreferencesV1) {
		payload.TaskSubscriptions = []string{"task-1"}
	})
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: plain.Owner, Repository: plain.Repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(owner, coordinator.Public().Hex(), binding, plain)
	if err != nil {
		t.Fatal(err)
	}
	facts := RecipientFacts{
		Principal: owner.Public().Hex(), Preferences: &sealed, PreferenceEventID: f.preferenceID,
		SourceVisibility:  Visibility{Readable: true, Complete: true},
		CurrentVisibility: Visibility{Readable: true, Complete: true}, VisibilityRevision: f.visibility,
	}
	input := f.input(facts)
	input.Source.Type, input.Source.Task = protocol.NotificationSourceComment, nil
	input.Source.Comment = &CommentFact{TaskID: "task-1", Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment}

	unopened := mustEvaluate(t, input)
	if len(unopened.Candidates) != 0 || input.Facts.Recipients[0].Preferences.Sealed == nil {
		t.Fatalf("unopened interests did not remain ciphertext and fail closed: %#v", unopened)
	}
	opened, err := nostrcrypto.OpenNotificationInterests(coordinator, coordinator.Public().Hex(), binding, sealed)
	if err != nil {
		t.Fatal(err)
	}
	input.Facts.Recipients[0].OpenedPreferences = &opened
	result := mustEvaluate(t, input)
	if len(result.Candidates) != 1 {
		t.Fatalf("opened candidates = %#v", result.Candidates)
	}
	wantDigest, err := protocol.NotificationPreferencesDigest(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Candidates[0].Evidence.Pins.PreferenceDigest; got != wantDigest {
		t.Fatalf("preference digest = %s, want sealed wire digest %s", got, wantDigest)
	}
}
