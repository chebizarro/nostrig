package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestNotifyPrefsSetSealsInterestFieldsForCoordinator(t *testing.T) {
	owner := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, owner)
	coordinator := gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"mutes":[{"subject_type":"task","subject":"task-2"}],"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", coordinator.Public().Hex(), "--index-db", fixture.indexDB)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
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
	if strings.Contains(envelope.Result.PreferenceEvent.Content, "task-allowed") || strings.Contains(envelope.Result.PreferenceEvent.Content, "task-2") {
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
		Owner: owner.Public().Hex(), Repository: repository, PolicyEventID: policyEvent,
	}, payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(opened.TaskSubscriptions) != 1 || opened.TaskSubscriptions[0] != "task-allowed" || len(opened.Mutes) != 1 {
		t.Fatalf("opened writer payload = %#v", opened)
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
