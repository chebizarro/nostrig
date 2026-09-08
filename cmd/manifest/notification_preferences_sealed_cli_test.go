package main

import (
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
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"mutes":[{"subject_type":"task","subject":"task-2"}],"task_subscriptions":["task-1"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--coordinator", coordinator.Public().Hex())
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
	if strings.Contains(envelope.Result.PreferenceEvent.Content, "task-1") || strings.Contains(envelope.Result.PreferenceEvent.Content, "task-2") {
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
	if len(opened.TaskSubscriptions) != 1 || opened.TaskSubscriptions[0] != "task-1" || len(opened.Mutes) != 1 {
		t.Fatalf("opened writer payload = %#v", opened)
	}
}
