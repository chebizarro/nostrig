package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func writeNotifyPrefsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prefs.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func notifyPrefsDocument(extra string) string {
	body := `{"enabled":true,"routes":[{"channel":"inbox","enabled":true,"schedule":{"mode":"immediate"}}]`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

// The CLI fills the pins a document has no business hard-coding and leaves
// everything the author wrote alone.
func TestNotifyPrefsValidateFillsPinsAndCanonicalizes(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-9","task-1"]`))

	output, err := runWorkflowCLI("notify-prefs", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--owner", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope notificationPreferencesValidation
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Valid || envelope.Schema != notificationPreferencesValidationSchema {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.Repository != repository || envelope.Owner != signer.Public().Hex() {
		t.Fatalf("pins were not filled: %#v", envelope)
	}
	if envelope.TaskSubscriptions != 2 || len(envelope.Digest) != 64 {
		t.Fatalf("envelope=%#v", envelope)
	}
}

// A typo is refused rather than published. An unknown field would otherwise
// mean a document that quietly says something other than what its author wrote,
// and they would not find out until a notification did or did not arrive.
func TestNotifyPrefsRefusesUnknownFields(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscribtions":["task-1"]`))

	output, err := runWorkflowCLI("notify-prefs", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
}

// A document that names somebody else is a statement about what they want, made
// by a person who is not them.
func TestNotifyPrefsSetRefusesAnotherOwner(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	var other gonostr.SecretKey
	other[31] = 68
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"owner":"`+other.Public().Hex()+`"`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "signer") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// The published entity is a complete, valid preference document.
func TestNotifyPrefsSetPublishesTheWholeDocument(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"mutes":[{"subject_type":"task","subject":"task-1"}]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope struct {
		Schema string `json:"schema"`
		Result struct {
			Owner           string `json:"owner"`
			Enabled         bool   `json:"enabled"`
			Routes          int    `json:"routes"`
			Mutes           int    `json:"mutes"`
			Digest          string `json:"digest"`
			PreferenceEvent struct {
				Content string `json:"content"`
			} `json:"preference_event"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != notificationPreferencesResultSchema {
		t.Fatalf("schema=%s", envelope.Schema)
	}
	if envelope.Result.Owner != signer.Public().Hex() || !envelope.Result.Enabled {
		t.Fatalf("result=%#v", envelope.Result)
	}
	if envelope.Result.Routes != 1 || envelope.Result.Mutes != 1 || len(envelope.Result.Digest) != 64 {
		t.Fatalf("result=%#v", envelope.Result)
	}
	var entity protocol.CollaborationEntity
	if err := json.Unmarshal([]byte(envelope.Result.PreferenceEvent.Content), &entity); err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeNotificationPreferences(entity)
	if err != nil {
		t.Fatalf("published entity is not valid preferences: %v", err)
	}
	if len(payload.Mutes) != 1 || payload.Mutes[0].Subject != "task-1" {
		t.Fatalf("payload=%#v", payload)
	}
}

// The route target is an opaque adapter reference its owner chose. The command
// result reports counts, never contents, so a terminal never becomes a place
// endpoint references are read out of.
func TestNotifyPrefsTextRowReportsCountsNotContents(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, `{"enabled":true,"routes":[{"channel":"webhook","target_ref":"ops/primary","enabled":true,"schedule":{"mode":"immediate"}}]}`)

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	row := strings.TrimSpace(output)
	if strings.Contains(row, "ops/primary") {
		t.Fatalf("the text row printed an endpoint reference: %q", row)
	}
	fields := strings.Split(row, "\t")
	if len(fields) != 8 || fields[0] != "notify-prefs" {
		t.Fatalf("row=%q", row)
	}
}

// Publishing needs the policy revision the document was written under, because
// a preference decides what happens under one authorization state.
func TestNotifyPrefsSetRequiresPolicyPins(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, _, _, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(""))
	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run", "--repo-addr", repository)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "--policy") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}
