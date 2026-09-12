package notificationworker_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCoordinatorMembershipValidationAcceptsValidSubscriptions(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "valid-index.db"))
	coordinator := gonostr.Generate()

	preferences, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.recipientID,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: f.recipientID, Repository: f.repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(f.recipient, coordinator.Public().Hex(), binding, preferences)
	if err != nil {
		t.Fatal(err)
	}
	prefEvent, err := nostrcrypto.BuildNotificationPreferencesEntityEvent(sealed, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := prefEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, prefEvent)

	organization, team, grantEvent := membershipGrantFixture(t, f, index, store, "fleet")
	completeDaemonTaskProjection(t, store, f, "task-1", team)

	authority := &sealedMembershipAuthority{}
	facts := notificationworker.IndexFactRepository{
		Store: store, Authority: authority, Roots: authority,
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator), RequireDecrypterForSealed: true,
	}
	generation, source := notificationSourceForEvent(t, store, f.repository, grantEvent.ID.Hex())
	input, err := facts.BuildEvaluationInput(context.Background(), notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: source,
		Policy:      notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: f.at.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.Facts.SkippedSealed != 0 {
		t.Fatalf("SkippedSealed = %d, want 0 (valid subscription)", input.Facts.SkippedSealed)
	}
	if len(input.Facts.Recipients) != 1 || input.Facts.Recipients[0].OpenedPreferences == nil {
		t.Fatalf("OpenedPreferences should not be nil for valid subscription: %#v", input.Facts.Recipients)
	}
	_ = organization
}

func TestCoordinatorMembershipValidationRefusesForbiddenSubscriptions(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "forbidden-index.db"))
	coordinator := gonostr.Generate()

	preferences, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.recipientID,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: f.recipientID, Repository: f.repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(f.recipient, coordinator.Public().Hex(), binding, preferences)
	if err != nil {
		t.Fatal(err)
	}
	prefEvent, err := nostrcrypto.BuildNotificationPreferencesEntityEvent(sealed, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := prefEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, prefEvent)

	_, team, grantEvent := membershipGrantFixture(t, f, index, store, "fleet")

	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.actorKey.Public().Hex(), f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	otherTeam, err := protocol.EntityCoordinate(protocol.EntityTeam, f.actorKey.Public().Hex(), organization, "rivals")
	if err != nil {
		t.Fatal(err)
	}
	completeDaemonTaskProjection(t, store, f, "task-1", otherTeam)

	authority := &sealedMembershipAuthority{}
	facts := notificationworker.IndexFactRepository{
		Store: store, Authority: authority, Roots: authority,
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator), RequireDecrypterForSealed: true,
	}
	generation, source := notificationSourceForEvent(t, store, f.repository, grantEvent.ID.Hex())
	input, err := facts.BuildEvaluationInput(context.Background(), notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: source,
		Policy:      notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: f.at.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.Facts.SkippedSealed != 1 {
		t.Fatalf("SkippedSealed = %d, want 1 (forbidden subscription)", input.Facts.SkippedSealed)
	}
	if len(input.Facts.Recipients) != 1 || input.Facts.Recipients[0].OpenedPreferences != nil {
		t.Fatalf("OpenedPreferences should be nil for forbidden subscription: %#v", input.Facts.Recipients)
	}
	_ = team
}

func TestCoordinatorNoDecrypterSealedAcceptedFallback(t *testing.T) {
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "nofallback-index.db"))
	coordinator := gonostr.Generate()

	preferences, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.recipientID,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: f.recipientID, Repository: f.repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(f.recipient, coordinator.Public().Hex(), binding, preferences)
	if err != nil {
		t.Fatal(err)
	}
	prefEvent, err := nostrcrypto.BuildNotificationPreferencesEntityEvent(sealed, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := prefEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, prefEvent)

	_, _, grantEvent := membershipGrantFixture(t, f, index, store, "fleet")

	authority := &sealedMembershipAuthority{}
	facts := notificationworker.IndexFactRepository{
		Store: store, Authority: authority, Roots: authority,
	}
	generation, source := notificationSourceForEvent(t, store, f.repository, grantEvent.ID.Hex())
	input, err := facts.BuildEvaluationInput(context.Background(), notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: source,
		Policy:      notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: f.at.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.Facts.SkippedSealed != 0 {
		t.Fatalf("SkippedSealed = %d, want 0 (fallback)", input.Facts.SkippedSealed)
	}
}

type sealedMembershipAuthority struct{}

func (sealedMembershipAuthority) ResolveRecipientRead(context.Context, notificationworker.ReadAuthorityRequest) (notificationworker.ReadAuthorityDecision, error) {
	visible := notification.Visibility{Readable: true, Complete: true}
	return notificationworker.ReadAuthorityDecision{AtSource: visible, Current: visible, Revision: strings.Repeat("d", 64)}, nil
}

func (sealedMembershipAuthority) ResolveRoot(_ context.Context, _, signer, _ string) (string, error) {
	return signer, nil
}

func membershipGrantFixture(t *testing.T, f acceptanceFixture, index *indexer.Indexer, store indexstore.Store, teamName string) (string, string, *gonostr.Event) {
	t.Helper()
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.actorKey.Public().Hex(), f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, f.actorKey.Public().Hex(), organization, teamName)
	if err != nil {
		t.Fatal(err)
	}
	grantEvent, err := nostrcrypto.BuildSecurityOperationEvent(nostrcrypto.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: team, Principal: f.recipientID,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		},
	}, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := grantEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, grantEvent)
	completeDaemonGrantProjection(t, store, f, organization, team, grantEvent)
	return organization, team, grantEvent
}
