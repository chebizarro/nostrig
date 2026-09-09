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

func notificationDaemonTestDependencies(t *testing.T, values map[string]string, workerPubKey string) notificationDaemonBootDependencies {
	t.Helper()
	return notificationDaemonBootDependencies{
		lookupEnv: func(name string) (string, bool) {
			value, ok := values[name]
			return value, ok
		},
		resolveSignerPublicKey: func(_ context.Context, bunkerURL string) (string, error) {
			if bunkerURL != "bunker://notification-worker" {
				t.Fatalf("resolved worker signer value = %q", bunkerURL)
			}
			return workerPubKey, nil
		},
		openIndex: func(ctx context.Context, path string) (notificationDaemonIndex, error) {
			return indexsqlite.Open(ctx, path, indexsqlite.Options{})
		},
	}
}

func TestNotificationDaemonBootRefusesMissingSignerReferenceWithTypedError(t *testing.T) {
	t.Chdir(t.TempDir())
	owner := gonostr.Generate().Public().Hex()
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", "30617:"+owner+":repo",
		"--index-db", filepath.Join(t.TempDir(), "index.db"),
		"--policy", "30910:"+owner+":policy",
		"--policy-event-id", strings.Repeat("a", 64))
	deps := notificationDaemonTestDependencies(t, nil, owner)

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
	owner := gonostr.Generate().Public().Hex()
	cmd, opts := parseNotificationDaemonBootOptions(t,
		"--repo-addr", "30617:"+owner+":repo",
		"--index-db", filepath.Join(t.TempDir(), "index.db"),
		"--policy", "30910:"+owner+":policy",
		"--policy-event-id", strings.Repeat("a", 64))
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER_SIGNER_REF": "raw-secret",
	}, owner)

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
	}, worker.Public().Hex())

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), "is not present in the local index") {
		t.Fatalf("missing policy pin error = %v", err)
	}
}

func TestNotificationDaemonBootRefusesWorkerCoordinatorSelfPinMismatch(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	pinnedCoordinator := gonostr.Generate()
	worker := gonostr.Generate()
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
	}, worker.Public().Hex())

	_, err := bootNotificationDaemon(cmd, opts, deps)
	if err == nil || !strings.Contains(err.Error(), worker.Public().Hex()) ||
		!strings.Contains(err.Error(), pinnedCoordinator.Public().Hex()) ||
		!strings.Contains(err.Error(), "policy-pinned coordinator self-check") {
		t.Fatalf("self-pin mismatch error = %v", err)
	}
}

func TestNotificationDaemonBootReturnsValidatedResolvedConfiguration(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	worker := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, worker.Public().Hex())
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
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY": "remote-decrypter://capability",
	}, worker.Public().Hex())

	resolved, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NotificationWorkerSignerRef != "env:MANIFEST_NOTIFICATION_WORKER" ||
		resolved.NotificationPolicyPin != policyPin ||
		resolved.NotificationCoordinatorCapabilityRef != "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY" ||
		strings.Join(resolved.NotificationRelayPublishURLs, ",") != "wss://notify.example" {
		t.Fatalf("validated resolved config = %#v", resolved)
	}
}
