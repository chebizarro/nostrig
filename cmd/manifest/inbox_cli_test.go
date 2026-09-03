package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func inboxCLISigner(t *testing.T) gonostr.SecretKey {
	t.Helper()
	var signer gonostr.SecretKey
	signer[31] = 67
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	t.Setenv("MANIFEST_RECIPIENT", signer.Public().Hex())
	return signer
}

func inboxCLIFixture(t *testing.T, signer gonostr.SecretKey) (repository, policy, policyEvent, key string) {
	t.Helper()
	author := signer.Public().Hex()
	repository = "30617:" + author + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + author + ":" + policyD, strings.Repeat("c", 64), strings.Repeat("7", 64)
}

// Every command resolves to a registered method. A CLI operation with no method
// is a command that authorizes and then fails with a message about something
// the caller never asked for.
func TestNotificationCommandSurfaceResolvesToRegisteredMethods(t *testing.T) {
	for command, operation := range map[string]string{
		"inbox list":       "inbox-list",
		"inbox read":       "inbox-read",
		"inbox snooze":     "inbox-snooze",
		"inbox dismiss":    "inbox-dismiss",
		"notify-prefs get": "notify-prefs-get",
		"notify-prefs set": "notify-prefs-set",
	} {
		if _, ok := taskfabric.MethodNameForCLIOperation(operation); !ok {
			t.Errorf("%s has no registry method", command)
		}
	}

	inbox := map[string]bool{}
	for _, sub := range newInboxCmd().Commands() {
		inbox[sub.Name()] = true
	}
	for _, name := range []string{"list", "read", "snooze", "dismiss"} {
		if !inbox[name] {
			t.Errorf("inbox %s is not registered", name)
		}
	}
	prefs := map[string]bool{}
	for _, sub := range newNotifyPrefsCmd().Commands() {
		prefs[sub.Name()] = true
	}
	for _, name := range []string{"get", "set", "validate"} {
		if !prefs[name] {
			t.Errorf("notify-prefs %s is not registered", name)
		}
	}
}

// A snooze without an instant is a usage error rather than a silent default:
// "later" is not a time, and picking one for the caller would defer their
// notification to a moment they never chose.
func TestInboxSnoozeRequiresAnExplicitInstant(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, key := inboxCLIFixture(t, signer)
	output, err := runWorkflowCLI("inbox", "snooze", key, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "--until") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// The signed payload is a complete restatement of one bucket's state, and the
// dry run shows exactly what would be published.
func TestInboxReadPublishesCompleteBucketState(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, key := inboxCLIFixture(t, signer)
	output, err := runWorkflowCLI("inbox", "read", key, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope struct {
		Schema string `json:"schema"`
		Result struct {
			Bucket         string `json:"bucket"`
			IdempotencyKey string `json:"idempotency_key"`
			Action         string `json:"action"`
			Owner          string `json:"owner"`
			ReadAt         int64  `json:"read_at"`
			InboxEvent     struct {
				Content string `json:"content"`
			} `json:"inbox_event"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != inboxResultSchema {
		t.Fatalf("schema=%s", envelope.Schema)
	}
	if envelope.Result.IdempotencyKey != key || envelope.Result.Action != string(protocol.InboxActionRead) {
		t.Fatalf("result=%#v", envelope.Result)
	}
	if envelope.Result.Owner != signer.Public().Hex() {
		t.Fatal("the owner is whoever signs")
	}
	if envelope.Result.ReadAt == 0 {
		t.Fatal("a read revision must carry the instant it was signed at")
	}
	if _, _, err := protocol.ParseInboxBucket(envelope.Result.Bucket); err != nil {
		t.Fatalf("bucket=%q err=%v", envelope.Result.Bucket, err)
	}
	// The published entity is a valid inbox state, not a rendering of one.
	var entity protocol.CollaborationEntity
	if err := json.Unmarshal([]byte(envelope.Result.InboxEvent.Content), &entity); err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeInboxState(entity)
	if err != nil {
		t.Fatalf("published entity is not a valid inbox state: %v", err)
	}
	if payload.Repository != repository || payload.Owner != signer.Public().Hex() {
		t.Fatalf("payload=%#v", payload)
	}
}

// A snooze that carries a read mark forward restates it at the instant it was
// actually signed, not at this revision's instant.
func TestInboxSnoozeCarriesAPreservedReadMarkAtItsOwnInstant(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, key := inboxCLIFixture(t, signer)
	readAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	output, err := runWorkflowCLI("inbox", "snooze", key, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--until", until.Format(time.RFC3339),
		"--expected-event-id", strings.Repeat("d", 64),
		"--keep-read-at", readAt.Format(time.RFC3339))
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope struct {
		Result struct {
			ReadAt       int64 `json:"read_at"`
			SnoozedUntil int64 `json:"snoozed_until"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Result.ReadAt != readAt.Unix() {
		t.Fatalf("preserved read mark = %d, want %d", envelope.Result.ReadAt, readAt.Unix())
	}
	if envelope.Result.SnoozedUntil != until.Unix() {
		t.Fatalf("snoozed_until = %d, want %d", envelope.Result.SnoozedUntil, until.Unix())
	}
}

// A snooze into the past is refused before anything is signed.
func TestInboxSnoozeRefusesAnInstantThatHasPassed(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, key := inboxCLIFixture(t, signer)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	output, err := runWorkflowCLI("inbox", "snooze", key, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--until", past)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
}

// A malformed idempotency key never reaches a signature.
func TestInboxActionsRefuseAMalformedKey(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	for _, action := range []string{"read", "dismiss"} {
		output, err := runWorkflowCLI("inbox", action, "not-a-key", "--json", "--dry-run",
			"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
		if commandErrorExitCode(err) != exitUsage {
			t.Fatalf("%s err=%v code=%d output=%s", action, err, commandErrorExitCode(err), output)
		}
	}
}

// The text row is identifiers and instants. A notification's subject lives in
// the signed delivery, and printing it here would put task content into a shell
// history and a terminal scrollback.
func TestInboxTextRowCarriesNoContent(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, key := inboxCLIFixture(t, signer)
	output, err := runWorkflowCLI("inbox", "read", key, "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	row := strings.TrimSpace(output)
	fields := strings.Split(row, "\t")
	if len(fields) != 5 || fields[0] != "inbox" || fields[1] != key {
		t.Fatalf("row=%q", row)
	}
	if strings.Contains(row, policy) || strings.Contains(row, repository) {
		t.Fatalf("row leaks coordinates it does not need: %q", row)
	}
}
