package main

import (
	"context"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func seedSealedNotificationPreference(t *testing.T, path, repository, policy, policyEvent string,
	owner, coordinator gonostr.SecretKey,
) {
	t.Helper()
	payload, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: repository, Owner: owner.Public().Hex(),
		Action: protocol.NotificationPreferenceActionSet, Policy: policy, PolicyEventID: policyEvent, Enabled: true,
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
		Owner: payload.Owner, Repository: repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(owner, coordinator.Public().Hex(), binding, payload)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
		Key:                  indexstore.NotificationPreferencesKey{Repository: repository, Owner: payload.Owner},
		ProjectionGeneration: "notification-subscriptions", Preferences: sealed,
		EventID: strings.Repeat("9", 64), Author: payload.Owner, CreatedAt: 10,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceNotificationPreferencesProjection(context.Background(), record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationDaemonBootRefusesSealedPreferencesWithoutCapability(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker, coordinator := gonostr.Generate(), gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	seedSealedNotificationPreference(t, fixture.indexDB, repository, policy, policyPin, owner, coordinator)
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository, "--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--policy", policy, "--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "sealed notification preferences") ||
		!strings.Contains(err.Error(), "notification_coordinator_capability_ref") {
		t.Fatalf("missing capability error = %v", err)
	}
}

func TestNotificationDaemonBootAllowsPlaintextPreferencesWithoutCapability(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, worker.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository, "--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--policy", policy, "--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
	}, worker)

	boot, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Index.Close()
	if boot.Decrypter != nil {
		t.Fatal("plaintext-only boot unexpectedly configured a decrypter")
	}
}

func TestNotificationDaemonBootRefusesRawCoordinatorSecretInProductionWithoutLeakingIt(t *testing.T) {
	t.Setenv("MANIFEST_ENV", "production")
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker, coordinator := gonostr.Generate(), gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository, "--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy, "--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": coordinator.Hex(),
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "forbidden when MANIFEST_ENV=production") {
		t.Fatalf("production secret error = %v", err)
	}
	if strings.Contains(err.Error(), coordinator.Hex()) {
		t.Fatal("production refusal leaked the coordinator secret")
	}
}

func TestNotificationDaemonBootRefusesHTTPCoordinatorCapability(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker, coordinator := gonostr.Generate(), gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository, "--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy, "--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": "https://decrypt.example/",
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "no longer supported") ||
		!strings.Contains(err.Error(), "bunker://") {
		t.Fatalf("http capability error = %v", err)
	}
}
