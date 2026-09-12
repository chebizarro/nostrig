package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/workspace"
)

func parseNotificationDaemonBootOptions(t *testing.T, args ...string) (*cobra.Command, notifyOptions) {
	t.Helper()
	var opts notifyOptions
	cmd := &cobra.Command{Use: "daemon"}
	cmd.SetContext(context.Background())
	addNotifyFlags(cmd, &opts)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	return cmd, opts
}

func notificationDaemonTestDependencies(t *testing.T, values map[string]string, workerKey gonostr.SecretKey) notificationDaemonBootDependencies {
	t.Helper()
	signer, err := nostrcrypto.NewPrivateKeySigner(workerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	return notificationDaemonBootDependencies{
		lookupEnv: func(name string) (string, bool) {
			value, ok := values[name]
			return value, ok
		},
		resolveWorkerSigner: func(_ context.Context, bunkerURL string) (notificationworker.DeliverySigner, string, error) {
			if bunkerURL != "bunker://notification-worker" {
				t.Fatalf("resolved worker signer value = %q", bunkerURL)
			}
			return signer, workerKey.Public().Hex(), nil
		},
		openIndex: func(ctx context.Context, path string) (notificationDaemonIndex, error) {
			return indexsqlite.Open(ctx, path, indexsqlite.Options{})
		},
	}
}

func TestNotificationDaemonBootRefusesMissingSignerReferenceWithTypedError(t *testing.T) {
	t.Chdir(t.TempDir())
	ownerKey := gonostr.Generate()
	owner := ownerKey.Public().Hex()
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", "30617:"+owner+":repo",
		"--index-db", filepath.Join(t.TempDir(), "index.db"),
		"--policy", "30910:"+owner+":policy",
		"--policy-event-id", strings.Repeat("a", 64))
	deps := notificationDaemonTestDependencies(t, nil, ownerKey)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	var referenceError *workspace.EnvReferenceError
	if !errors.As(err, &referenceError) {
		t.Fatalf("error = %T %v, want *workspace.EnvReferenceError", err, err)
	}
	if referenceError.Field != "notification_worker_signer_ref" {
		t.Fatalf("typed error field = %q", referenceError.Field)
	}
}

func TestNotificationDaemonBootRefusesMalformedSignerReferenceWithObservedValue(t *testing.T) {
	t.Chdir(t.TempDir())
	ownerKey := gonostr.Generate()
	owner := ownerKey.Public().Hex()
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", "30617:"+owner+":repo",
		"--index-db", filepath.Join(t.TempDir(), "index.db"),
		"--policy", "30910:"+owner+":policy",
		"--policy-event-id", strings.Repeat("a", 64))
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER_SIGNER_REF": "raw-secret",
	}, ownerKey)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "MANIFEST_NOTIFICATION_WORKER_SIGNER_REF") ||
		!strings.Contains(err.Error(), `"raw-secret"`) {
		t.Fatalf("malformed reference error = %v", err)
	}
}

func TestNotificationDaemonBootRefusesPolicyPinMissingFromIndex(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--policy", policy,
		"--policy-event-id", strings.Repeat("f", 64))
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "is not present in the local index") {
		t.Fatalf("missing policy pin error = %v", err)
	}
}

func TestNotificationDaemonBootRefusesCoordinatorCapabilityPinMismatch(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	pinnedCoordinator := gonostr.Generate()
	capability := gonostr.Generate()
	worker := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, pinnedCoordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": capability.Hex(),
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), capability.Public().Hex()) ||
		strings.Contains(err.Error(), worker.Public().Hex()) ||
		!strings.Contains(err.Error(), pinnedCoordinator.Public().Hex()) ||
		!strings.Contains(err.Error(), "does not satisfy policy pin") {
		t.Fatalf("capability pin mismatch error = %v", err)
	}
}

func TestNotificationDaemonBootReturnsValidatedResolvedConfiguration(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-publish-relay", "wss://notify.example",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": coordinator.Hex(),
	}, worker)

	boot, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Index.Close()
	resolved := boot.Resolved
	if boot.Decrypter == nil || resolved.NotificationWorkerSignerRef != "env:MANIFEST_NOTIFICATION_WORKER" ||
		resolved.NotificationPolicyPin != policyPin ||
		resolved.NotificationCoordinatorCapabilityRef != "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY" ||
		strings.Join(resolved.NotificationRelayPublishURLs, ",") != "wss://notify.example" {
		t.Fatalf("validated boot fields: decrypter=%t signer_ref=%q policy_pin=%q capability_ref=%q relays=%q",
			boot.Decrypter != nil, resolved.NotificationWorkerSignerRef, resolved.NotificationPolicyPin,
			resolved.NotificationCoordinatorCapabilityRef, resolved.NotificationRelayPublishURLs)
	}
}

func TestNotificationDaemonBootRefusesSingleKeyWorkerPinMismatch(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	pinnedCoordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, pinnedCoordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
	}, worker)

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), worker.Public().Hex()) ||
		!strings.Contains(err.Error(), "does not satisfy policy pin") ||
		!strings.Contains(err.Error(), "single-key mode") {
		t.Fatalf("single-key worker pin mismatch error = %v", err)
	}
}

func TestNotificationDaemonBootAcceptsSingleKeyWorkerPinMatch(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, worker.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
	}, worker)

	boot, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Index.Close()
	if boot.Decrypter != nil {
		t.Fatal("single-key mode should not create a decrypter")
	}
}

type stubCoordinatorBunker struct {
	pubkey  gonostr.PubKey
	signErr error
}

func (s stubCoordinatorBunker) Decrypt(context.Context, string, gonostr.PubKey) (string, error) {
	return "", errors.New("decrypt is not exercised at boot")
}

func (s stubCoordinatorBunker) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return s.pubkey, nil
}

func (s stubCoordinatorBunker) SignEvent(context.Context, *gonostr.Event) error {
	return s.signErr
}

func TestNotificationDaemonBootAcceptsBunkerCoordinatorCapability(t *testing.T) {
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY", "772266dca45c8e38f1f5dcdd3b7c4a2ea2b0e8b4c6a4d0e2f0a1b2c3d4e5f607")
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": "bunker://coordinator.example?relay=wss://relay.example",
	}, worker)
	var gotURL, gotKey string
	deps.connectCoordinatorBunker = func(_ context.Context, bunkerURL, clientSecretKey string) (nostrcrypto.BunkerDecryptClient, error) {
		gotURL, gotKey = bunkerURL, clientSecretKey
		return stubCoordinatorBunker{pubkey: coordinator.Public()}, nil
	}

	boot, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Index.Close()
	if boot.Decrypter == nil {
		t.Fatal("bunker capability did not configure a decrypter")
	}
	if gotURL != "bunker://coordinator.example?relay=wss://relay.example" || gotKey != "772266dca45c8e38f1f5dcdd3b7c4a2ea2b0e8b4c6a4d0e2f0a1b2c3d4e5f607" {
		t.Fatalf("bunker connect args url=%q key=%q", gotURL, gotKey)
	}
}

func TestNotificationDaemonBootRefusesBunkerCoordinatorPinMismatch(t *testing.T) {
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY", "772266dca45c8e38f1f5dcdd3b7c4a2ea2b0e8b4c6a4d0e2f0a1b2c3d4e5f607")
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	coordinator := gonostr.Generate()
	impostor := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                 "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": "bunker://coordinator.example?relay=wss://relay.example",
	}, worker)
	deps.connectCoordinatorBunker = func(context.Context, string, string) (nostrcrypto.BunkerDecryptClient, error) {
		return stubCoordinatorBunker{pubkey: impostor.Public()}, nil
	}

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "does not match policy-pinned coordinator") ||
		!strings.Contains(err.Error(), coordinator.Public().Hex()) {
		t.Fatalf("bunker pin mismatch error = %v", err)
	}
}

func TestNotificationDaemonBootCanaryProbeIsOptIn(t *testing.T) {
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY", "772266dca45c8e38f1f5dcdd3b7c4a2ea2b0e8b4c6a4d0e2f0a1b2c3d4e5f607")
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", repository,
		"--index-db", fixture.indexDB,
		"--notification-worker-signer-ref", "env:MANIFEST_NOTIFICATION_WORKER",
		"--notification-coordinator-capability-ref", "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
		"--policy", policy,
		"--policy-event-id", policyPin)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER":                   "bunker://notification-worker",
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY":   "bunker://coordinator.example?relay=wss://relay.example",
		"MANIFEST_NOTIFICATION_COORDINATOR_CANARY_PROBE": "true",
	}, worker)
	deps.connectCoordinatorBunker = func(context.Context, string, string) (nostrcrypto.BunkerDecryptClient, error) {
		return stubCoordinatorBunker{pubkey: coordinator.Public()}, nil
	}

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "canary") {
		t.Fatalf("canary probe error = %v", err)
	}
}
