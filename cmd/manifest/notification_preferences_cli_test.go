package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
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

type notificationSubscriptionFixture struct {
	indexDB     string
	allowedTeam string
	deniedTeam  string
}

func seedNotificationSubscriptionIndex(t *testing.T, repository, writer string) notificationSubscriptionFixture {
	t.Helper()
	fixture := notificationSubscriptionFixture{
		indexDB:     filepath.Join(t.TempDir(), "notification-subscriptions.db"),
		allowedTeam: notificationSubscriptionTeam(repository, "allowed"),
		deniedTeam:  notificationSubscriptionTeam(repository, "denied"),
	}
	store, err := indexsqlite.Open(context.Background(), fixture.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: repository, GenerationID: "notification-subscriptions", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		for ordinal, task := range []struct{ id, team string }{
			{id: "task-allowed", team: fixture.allowedTeam},
			{id: "task-denied", team: fixture.deniedTeam},
		} {
			record, err := notificationSubscriptionTaskRecord(repository, task.id, task.team, ordinal+1)
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		grant, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
			Key: indexstore.RoleGrantKey{Repository: repository, Team: fixture.allowedTeam, Principal: writer},
			ProjectionGeneration: "notification-subscriptions", GrantID: strings.Repeat("3", 64),
			State: protocol.RoleGrantActive, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
			RepositoryScopes: []string{repository}, DelegationDepth: 1, IssuedAt: 2,
			IssuedByEventID: strings.Repeat("3", 64), SecurityFrontier: []string{strings.Repeat("3", 64)},
			Policy: "policy", PolicyEventID: strings.Repeat("4", 64), Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ReplaceRoleGrantProjection(ctx, grant, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, "notification-subscriptions", "")
	}); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func notificationSubscriptionTeam(repository, id string) string {
	parts := strings.SplitN(repository, ":", 3)
	if len(parts) != 3 {
		panic("invalid repository coordinate")
	}
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, parts[1], repository, "notifications")
	if err != nil {
		panic(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, parts[1], organization, id)
	if err != nil {
		panic(err)
	}
	return team
}

func notificationSubscriptionTaskRecord(repository, taskID, team string, ordinal int) (indexstore.TaskRecord, error) {
	frontier := []string{}
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: repository, ProtocolVersion: "3", MaterializerVersion: "test",
		CompatibilityRevision: strings.Repeat(string(rune('a'+ordinal)), 64), Frontier: frontier,
		FrontierDigest: protocol.FrontierDigest(frontier),
		Task: protocol.TaskStateV3{ID: taskID, Repository: repository, TeamID: team, Title: taskID},
	})
	if err != nil {
		return indexstore.TaskRecord{}, err
	}
	return indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: repository, TaskID: taskID}, ProjectionGeneration: "notification-subscriptions",
		CheckpointJSON: checkpoint, Frontier: frontier, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test",
	})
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
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "false")
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"mutes":[{"subject_type":"task","subject":"task-1"}]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	warning := notificationPreferencesPlaintextWarning + "\n"
	if !strings.HasPrefix(output, warning) {
		t.Fatalf("plaintext write warning = %q, want prefix %q", output, warning)
	}
	output = strings.TrimPrefix(output, warning)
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
	t.Setenv("NOTIFY_PREFS_REQUIRE_COORDINATOR", "false")
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, `{"enabled":true,"routes":[{"channel":"webhook","target_ref":"ops/primary","enabled":true,"schedule":{"mode":"immediate"}}]}`)

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	warning := notificationPreferencesPlaintextWarning + "\n"
	if !strings.HasPrefix(output, warning) {
		t.Fatalf("plaintext write warning = %q, want prefix %q", output, warning)
	}
	row := strings.TrimSpace(strings.TrimPrefix(output, warning))
	if strings.Contains(row, "ops/primary") {
		t.Fatalf("the text row printed an endpoint reference: %q", row)
	}
	fields := strings.Split(row, "\t")
	if len(fields) != 8 || fields[0] != "notify-prefs" {
		t.Fatalf("row=%q", row)
	}
}

func TestNotifyPrefsSetAcceptsTaskSubscriptionWithTeamGrant(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	fixture := seedNotificationSubscriptionIndex(t, repository, signer.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--index-db", fixture.indexDB)
	if err != nil {
		t.Fatalf("granted subscription err=%v output=%s", err, output)
	}
}

func TestNotifyPrefsSetRefusesTaskSubscriptionWithoutTeamGrant(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	fixture := seedNotificationSubscriptionIndex(t, repository, signer.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-denied"]`))

	_, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--index-db", fixture.indexDB)
	assertNotificationSubscriptionUnauthorized(t, err)
}

func TestNotifyPrefsSetRefusesMixedTaskSubscriptionsAsWholeDocument(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	fixture := seedNotificationSubscriptionIndex(t, repository, signer.Public().Hex())
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":["task-allowed","task-denied"]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--index-db", fixture.indexDB)
	assertNotificationSubscriptionUnauthorized(t, err)
	if strings.Contains(output, `"valid":true`) || strings.Contains(output, `"preference_event"`) {
		t.Fatalf("mixed subscription produced a partial publication: %s", output)
	}
}

func TestNotifyPrefsSetAcceptsEmptyTaskSubscriptionsWithoutIndex(t *testing.T) {
	signer := inboxCLISigner(t)
	repository, policy, policyEvent, _ := inboxCLIFixture(t, signer)
	path := writeNotifyPrefsFile(t, notifyPrefsDocument(`"task_subscriptions":[]`))

	output, err := runWorkflowCLI("notify-prefs", "set", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("empty subscriptions required an index: err=%v output=%s", err, output)
	}
}

func assertNotificationSubscriptionUnauthorized(t *testing.T, err error) {
	t.Helper()
	if commandErrorExitCode(err) != exitRejected {
		t.Fatalf("subscription refusal err=%v exit=%d", err, commandErrorExitCode(err))
	}
	kind, code, _, _, _ := cliapp.ErrorMetadata(err)
	if kind != cliapp.ErrorRejected || code != string(cliapp.ReasonNotificationSubscriptionUnauthorized) {
		t.Fatalf("subscription refusal kind=%s code=%s err=%v", kind, code, err)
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
