package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func workflowCLIFixture(t *testing.T) (repository, policy, policyEvent string) {
	t.Helper()
	var owner gonostr.SecretKey
	owner[31] = 41
	repository = "30617:" + owner.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + owner.Public().Hex() + ":" + policyD, strings.Repeat("c", 64)
}

func writeWorkflowFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "workflow.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func workflowCLIDocument(states string) string {
	return `{"initial_state_id":"backlog",` + states + `,
"priorities":[{"value":0,"name":"Critical"},{"value":1,"name":"High"},{"value":2,"name":"Medium"},{"value":3,"name":"Low"},{"value":4,"name":"Later"}],
"transitions":[{"from_state_id":"backlog","to_state_id":"started","actors":["any-authorized"]}]}`
}

func runWorkflowCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}

func TestWorkflowValidateCLIFillsPinsAndCanonicalizes(t *testing.T) {
	repository, policy, policyEvent := workflowCLIFixture(t)
	path := writeWorkflowFile(t, workflowCLIDocument(`"states":[{"id":"started","name":"Started","category":"started"},{"id":"backlog","name":"Backlog","category":"backlog"}]`))
	output, err := runWorkflowCLI("workflow", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope workflowValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Valid || envelope.Scope != repository || envelope.States != 2 || envelope.Transitions != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
}

func TestWorkflowValidateCLIRefusesInvalidConfiguration(t *testing.T) {
	repository, policy, policyEvent := workflowCLIFixture(t)
	path := writeWorkflowFile(t, workflowCLIDocument(`"states":[{"id":"backlog","name":"Backlog","category":"wip"},{"id":"started","name":"Started","category":"started"}]`))
	output, err := runWorkflowCLI("workflow", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	var envelope workflowValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Valid || !strings.Contains(envelope.Error, "status categories") {
		t.Fatalf("envelope=%#v", envelope)
	}
}

func TestWorkflowValidateCLIRefusesFlagDisagreement(t *testing.T) {
	repository, policy, policyEvent := workflowCLIFixture(t)
	document := `{"repository":"` + repository + `","policy":"` + policy + `","policy_event_id":"` + policyEvent + `",` +
		strings.TrimPrefix(workflowCLIDocument(`"states":[{"id":"backlog","name":"Backlog","category":"backlog"},{"id":"started","name":"Started","category":"started"}]`), `{`)
	path := writeWorkflowFile(t, document)
	output, err := runWorkflowCLI("workflow", "validate", path, "--json",
		"--repo-addr", "30617:"+strings.Repeat("b", 64)+":other", "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output, "disagrees with the flag") {
		t.Fatalf("output=%s", output)
	}
}

func TestWorkflowValidateCLIRefusesUnknownField(t *testing.T) {
	repository, policy, policyEvent := workflowCLIFixture(t)
	path := writeWorkflowFile(t, `{"initial_state_id":"backlog","surprise":true,"states":[],"priorities":[],"transitions":[]}`)
	output, err := runWorkflowCLI("workflow", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output, "surprise") {
		t.Fatalf("an unknown field must be named in the refusal: %s", output)
	}
}

// seedWorkflowProjection writes projected configurations into the fixture's
// index so the local read commands answer from real projection rows.
func seedWorkflowProjection(t *testing.T, f teamPolicyCLIFixture, teamScoped bool, completeness indexstore.Completeness) (repositoryEvent, teamEvent string) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const generation = "live-v1"
	configuration := func(team string) protocol.WorkflowConfigurationV1 {
		return protocol.WorkflowConfigurationV1{
			Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository, Team: team,
			Policy: f.policy, PolicyEventID: f.policyEvent, InitialStateID: "backlog",
			States: []protocol.WorkflowStateDefinition{
				{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
				{ID: "started", Name: "Started", Category: protocol.StatusStarted},
			},
			Priorities: []protocol.WorkflowPriorityDefinition{
				{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
				{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
			},
			Transitions: []protocol.WorkflowTransition{
				{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			},
		}
	}
	write := func(tx indexstore.WriteTx, team, eventID string, createdAt int64) error {
		payload := configuration(team)
		scope, err := payload.Scope()
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
			Key: indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: scope}, ProjectionGeneration: generation,
			Configuration: payload, EventID: eventID, Author: f.owner, CreatedAt: createdAt, Completeness: completeness,
		})
		if err != nil {
			return err
		}
		if err := tx.PutWorkflowConfigurationRevision(ctx, record); err != nil {
			return err
		}
		_, err = tx.ReplaceWorkflowConfigurationProjection(ctx, record, 0)
		return err
	}
	repositoryEvent, teamEvent = strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := write(tx, "", repositoryEvent, 1_700_000_000); err != nil {
			return err
		}
		if !teamScoped {
			return nil
		}
		return write(tx, f.team, teamEvent, 1_700_000_100)
	}); err != nil {
		t.Fatal(err)
	}
	return repositoryEvent, teamEvent
}

func TestWorkflowGetCLIReadsTheEffectiveScope(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	repositoryEvent, teamEvent := seedWorkflowProjection(t, f, true, indexstore.CompletenessComplete)

	output, err := runTeamPolicyCLI("workflow", "get", "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope workflowReadEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Found || envelope.Configuration.EventID != repositoryEvent || envelope.Scope != f.repository {
		t.Fatalf("repository envelope=%#v", envelope)
	}

	output, err = runTeamPolicyCLI("workflow", "get", "--json", "--team", f.team)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Configuration.EventID != teamEvent || envelope.Scope != f.team {
		t.Fatalf("team envelope=%#v", envelope)
	}

	// An exact retained revision is readable by event ID.
	output, err = runTeamPolicyCLI("workflow", "get", "--json", "--event-id", repositoryEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Configuration.EventID != repositoryEvent {
		t.Fatalf("revision envelope=%#v", envelope)
	}

	list, err := runTeamPolicyCLI("workflow", "list", "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, list)
	}
	var listing workflowListEnvelope
	if err := json.Unmarshal([]byte(list), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Configurations) != 2 {
		t.Fatalf("listing=%#v", listing)
	}
}

func TestWorkflowGetCLIAbsentAndIncompleteExits(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	seedWorkflowProjection(t, f, false, indexstore.CompletenessComplete)

	// A team that has published nothing does not inherit the repository's
	// configuration; it reports not-found.
	output, err := runTeamPolicyCLI("workflow", "get", "--json", "--team", f.team)
	if commandErrorExitCode(err) != exitNotFound {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}

	incomplete := newTeamPolicyCLIFixture(t)
	seedWorkflowProjection(t, incomplete, false, indexstore.CompletenessPendingParents)
	output, err = runTeamPolicyCLI("workflow", "get", "--json")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if output, err = runTeamPolicyCLI("workflow", "get", "--json", "--allow-incomplete"); err != nil {
		t.Fatalf("qualified evidence may be accepted explicitly: err=%v output=%s", err, output)
	}
}

func TestWorkflowPublishCLIDryRunSignsTheCanonicalEntity(t *testing.T) {
	repository, policy, policyEvent := workflowCLIFixture(t)
	var signer gonostr.SecretKey
	signer[31] = 42
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	t.Setenv("MANIFEST_RECIPIENT", signer.Public().Hex())
	path := writeWorkflowFile(t, workflowCLIDocument(`"states":[{"id":"backlog","name":"Backlog","category":"backlog"},{"id":"started","name":"Started","category":"started"}]`))

	output, err := runWorkflowCLI("workflow", "publish", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != workflowResultSchema || !envelope.DryRun || len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	entityEvent := envelope.Events[0]
	entity, err := protocol.ValidateCollaborationEntityEvent(entityEvent)
	if err != nil {
		t.Fatal(err)
	}
	configuration, err := protocol.DecodeWorkflowConfiguration(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Repository != repository || configuration.PolicyEventID != policyEvent {
		t.Fatalf("configuration=%+v", configuration)
	}
	if entityEvent.PubKey.Hex() != signer.Public().Hex() {
		t.Fatalf("the configuration must be signed by the caller, got %s", entityEvent.PubKey.Hex())
	}
	if len(envelope.SubmittedEvidenceIDs) != 1 || envelope.SubmittedEvidenceIDs[0] != entityEvent.ID.Hex() {
		t.Fatalf("evidence=%v", envelope.SubmittedEvidenceIDs)
	}
}
