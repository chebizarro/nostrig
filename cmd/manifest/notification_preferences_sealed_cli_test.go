package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestNotifyPrefsSetSealsInterestFieldsForCoordinator(t *testing.T) {
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "false")
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyEvent = seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"mutes":[{"subject_type":"task","subject":"task-allowed"}],"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", coordinator.Public().Hex(), "--index-db", fixture.indexDB)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if strings.Contains(output, notificationPreferencesPlaintextWarning) {
		t.Fatalf("coordinator-backed write emitted plaintext warning: %s", output)
	}
	var envelope struct {
		Result struct {
			Digest          string `json:"digest"`
			PreferenceEvent struct {
				Content string `json:"content"`
			} `json:"preference_event"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if strings.Contains(envelope.Result.PreferenceEvent.Content, "task-allowed") {
		t.Fatalf("published event exposed interest identifiers: %s", envelope.Result.PreferenceEvent.Content)
	}
	var entity protocol.CollaborationEntity
	if err := json.Unmarshal([]byte(envelope.Result.PreferenceEvent.Content), &entity); err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeNotificationPreferences(entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Sealed == nil || payload.Sealed.Recipient != coordinator.Public().Hex() ||
		len(payload.Mutes) != 0 || len(payload.TaskSubscriptions) != 0 {
		t.Fatalf("writer did not produce the sealed variant: %#v", payload)
	}
	wantDigest, err := protocol.NotificationPreferencesDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Result.Digest != wantDigest {
		t.Fatalf("command digest = %s, want sealed payload digest %s", envelope.Result.Digest, wantDigest)
	}
	opened, err := nostrcrypto.OpenNotificationInterests(coordinator, coordinator.Public().Hex(), nostrcrypto.NotificationPreferencesBinding{
		Owner: owner.Public().Hex(), Repository: repository, Recipient: coordinator.Public().Hex(),
	}, payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(opened.TaskSubscriptions) != 1 || opened.TaskSubscriptions[0] != "task-allowed" || len(opened.Mutes) != 1 {
		t.Fatalf("opened writer payload = %#v", opened)
	}
}

func TestNotifyPrefsSetWarnsAndPublishesPlaintextWithoutCoordinator(t *testing.T) {
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "false")
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--index-db", fixture.indexDB)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	warning := notificationPreferencesPlaintextWarning + "\n"
	if !strings.HasPrefix(output, warning) {
		t.Fatalf("plaintext write warning = %q, want prefix %q", output, warning)
	}
	var envelope struct {
		Result struct {
			PreferenceEvent struct {
				Content string `json:"content"`
			} `json:"preference_event"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(output, warning)), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if !strings.Contains(envelope.Result.PreferenceEvent.Content, "task-allowed") {
		t.Fatalf("grace-period write did not publish the plaintext task subscription: %s", envelope.Result.PreferenceEvent.Content)
	}
}

func TestNotifyPrefsSetRefusesPlaintextAfterCoordinatorCutover(t *testing.T) {
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "true")
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v exit=%d output=%s", err, commandErrorExitCode(err), output)
	}
	kind, code, _, _, _ := cliapp.ErrorMetadata(err)
	if kind != cliapp.ErrorUsage || code != string(cliapp.ReasonNotificationPrefsPlaintextRefused) {
		t.Fatalf("plaintext refusal kind=%s code=%s err=%v", kind, code, err)
	}
	if strings.Contains(output, `"preference_event"`) {
		t.Fatalf("refused plaintext write produced an event: %s", output)
	}
}

func TestNotifyPrefsSetSealsWhenCoordinatorCutoverIsRequired(t *testing.T) {
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "true")
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyEvent = seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", coordinator.Public().Hex(), "--index-db", fixture.indexDB)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if strings.Contains(output, notificationPreferencesPlaintextWarning) || strings.Contains(output, "task-allowed") {
		t.Fatalf("required coordinator write exposed plaintext interests: %s", output)
	}
	var envelope struct {
		Result struct {
			PreferenceEvent struct {
				Content string `json:"content"`
			} `json:"preference_event"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	var entity protocol.CollaborationEntity
	if err := json.Unmarshal([]byte(envelope.Result.PreferenceEvent.Content), &entity); err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeNotificationPreferences(entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Sealed == nil || payload.Sealed.Recipient != coordinator.Public().Hex() || len(payload.TaskSubscriptions) != 0 {
		t.Fatalf("required coordinator write did not produce the sealed variant: %#v", payload)
	}
}

func TestNotifyPrefsSetRefusesCoordinatorThatDiffersFromReferencedPolicy(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	pinnedCoordinator := gonostr.Generate()
	providedCoordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyEvent = seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, pinnedCoordinator.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", providedCoordinator.Public().Hex(), "--index-db", fixture.indexDB)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("coordinator mismatch err=%v exit=%d output=%s", err, commandErrorExitCode(err), output)
	}
	kind, code, _, _, _ := cliapp.ErrorMetadata(err)
	if kind != cliapp.ErrorUsage || code != string(cliapp.ReasonNotificationPrefsCoordinatorMismatch) {
		t.Fatalf("coordinator mismatch kind=%s code=%s err=%v", kind, code, err)
	}
	if strings.Contains(output, `"preference_event"`) {
		t.Fatalf("coordinator mismatch produced an event: %s", output)
	}
}

func TestNotifyPrefsSubscriptionGuardRunsBeforeCoordinatorSealing(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-denied"]`))

	called := false
	previous := sealNotificationInterests
	sealNotificationInterests = func(_ context.Context, _ nostrcrypto.NotificationInterestEncrypter, _ string, _ nostrcrypto.NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
		called = true
		return payload, nil
	}
	t.Cleanup(func() { sealNotificationInterests = previous })

	_, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", coordinator.Public().Hex(), "--index-db", fixture.indexDB)
	assertNotificationSubscriptionUnauthorized(t, err)
	if called {
		t.Fatal("unauthorized task subscriptions reached the coordinator sealing step")
	}
}
