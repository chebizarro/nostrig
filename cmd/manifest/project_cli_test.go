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

func projectCLISigner(t *testing.T) gonostr.SecretKey {
	t.Helper()
	var signer gonostr.SecretKey
	signer[31] = 52
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	t.Setenv("MANIFEST_RECIPIENT", signer.Public().Hex())
	return signer
}

func projectCLIFixture(t *testing.T, signer gonostr.SecretKey) (repository, policy, policyEvent string) {
	t.Helper()
	repository = "30617:" + signer.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + signer.Public().Hex() + ":" + policyD, strings.Repeat("c", 64)
}

func writeProjectFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "project.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// projectCLIDocument is the minimum a caller has to write. Everything the CLI
// can derive -- schema, variant, owner, and the stable coordinate -- is absent
// on purpose, because that is the path most authors will take.
func projectCLIDocument(extra string) string {
	body := `{"id":"roadmap","name":"Roadmap","status":"in-progress","health":"on-track","priority":2,` +
		`"rollup_policy":{"include_tasks":true,"subprojects":"direct"},"roadmap_rank":100`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func TestProjectValidateCLIFillsPinsAndCanonicalizes(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	path := writeProjectFile(t, projectCLIDocument(""))
	output, err := runWorkflowCLI("project", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope projectValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	want, err := protocol.ProjectCoordinate(protocol.EntityProject, signer.Public().Hex(), repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	if !envelope.Valid || envelope.Coordinate != want || envelope.Variant != "project" || envelope.Archived {
		t.Fatalf("envelope=%#v", envelope)
	}
}

func TestProjectValidateCLIRefusesInvalidAndDisagreeingDocuments(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	author := signer.Public().Hex()

	for name, document := range map[string]string{
		"unknown status":        projectCLIDocument(`"status":"shipped"`),
		"unknown health":        projectCLIDocument(`"health":"green"`),
		"priority out of range": projectCLIDocument(`"priority":9`),
		"unknown field":         projectCLIDocument(`"surprise":true`),
		"uppercase id":          `{"id":"Roadmap","name":"Roadmap","status":"backlog","health":"on-track","priority":2,"rollup_policy":{"include_tasks":true,"subprojects":"none"},"roadmap_rank":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeProjectFile(t, document)
			output, err := runWorkflowCLI("project", "validate", path, "--json",
				"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--author", author)
			if commandErrorExitCode(err) != exitConflict {
				t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
			}
			var envelope projectValidationEnvelope
			if err := json.Unmarshal([]byte(output), &envelope); err != nil {
				t.Fatalf("output=%s err=%v", output, err)
			}
			if envelope.Valid || envelope.Error == "" {
				t.Fatalf("envelope=%#v", envelope)
			}
		})
	}

	// A flag fills an absent field; it never overrides one the file states.
	stated := projectCLIDocument(`"repository":"` + repository + `"`)
	path := writeProjectFile(t, stated)
	output, err := runWorkflowCLI("project", "validate", path, "--json",
		"--repo-addr", "30617:"+strings.Repeat("b", 64)+":other",
		"--policy", policy, "--policy-event-id", policyEvent, "--author", author)
	if commandErrorExitCode(err) != exitConflict || !strings.Contains(output, "disagrees with the flag") {
		t.Fatalf("err=%v output=%s", err, output)
	}
}

// A dry-run create signs the canonical entity and submits nothing. The signed
// bytes are what a service would republish, so this is where the CLI's
// canonicalization is proven rather than assumed.
func TestProjectCreateCLIDryRunSignsTheCanonicalEntity(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	path := writeProjectFile(t, projectCLIDocument(""))

	output, err := runWorkflowCLI("project", "create", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != projectResultSchema || !envelope.DryRun || len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	entityEvent := envelope.Events[0]
	entity, err := protocol.ValidateCollaborationEntityEvent(entityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntityProject || entity.Scope != repository {
		t.Fatalf("entity identity = %s/%s", entity.Type, entity.Scope)
	}
	payload, err := protocol.DecodeProject(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Owner != signer.Public().Hex() {
		t.Fatalf("owner = %s, want the signer", payload.Owner)
	}
	want, err := protocol.ProjectCoordinate(protocol.EntityProject, signer.Public().Hex(), repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	if payload.ProjectCoordinate != want {
		t.Fatalf("coordinate = %s, want %s", payload.ProjectCoordinate, want)
	}
	if entityEvent.PubKey.Hex() != signer.Public().Hex() {
		t.Fatalf("the project must be signed by the caller, got %s", entityEvent.PubKey.Hex())
	}
	if len(envelope.SubmittedEvidenceIDs) != 1 || envelope.SubmittedEvidenceIDs[0] != entityEvent.ID.Hex() {
		t.Fatalf("evidence=%v", envelope.SubmittedEvidenceIDs)
	}
}

func TestProjectUpdateCLIRequiresACompareAndSwapToken(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	path := writeProjectFile(t, projectCLIDocument(`"previous_event_id":"`+strings.Repeat("e", 64)+`"`))

	output, err := runWorkflowCLI("project", "update", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "expected-event-id") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// A command publishes the family it names. Without this a project document
// could be published by the initiative command, and a grant scoped to
// initiatives would silently cover projects too.
func TestProjectCommandsRefuseTheWrongVariant(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)

	initiativeDocument := writeProjectFile(t, projectCLIDocument(`"variant":"initiative"`))
	output, err := runWorkflowCLI("project", "create", initiativeDocument, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("project create accepted an initiative: err=%v output=%s", err, output)
	}

	projectDocument := writeProjectFile(t, projectCLIDocument(`"variant":"project"`))
	output, err = runWorkflowCLI("initiative", "create", projectDocument, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("initiative create accepted a project: err=%v output=%s", err, output)
	}
}

// The initiative command forces its variant, so an author who states nothing
// gets an initiative rather than the project default.
func TestInitiativeCreateCLIForcesTheInitiativeVariant(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	path := writeProjectFile(t, projectCLIDocument(""))

	output, err := runWorkflowCLI("initiative", "create", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntityInitiative {
		t.Fatalf("entity type = %s, want %s", entity.Type, protocol.EntityInitiative)
	}
	payload, err := protocol.DecodeProject(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Variant != protocol.ProjectVariantInitiative {
		t.Fatalf("variant = %s", payload.Variant)
	}
}

// Archiving publishes a full successor with archived_at set, so what the
// archived project says is what its author signed rather than whatever the
// service happened to hold.
func TestProjectArchiveCLIPublishesAFullSuccessor(t *testing.T) {
	signer := projectCLISigner(t)
	repository, policy, policyEvent := projectCLIFixture(t, signer)
	previous := strings.Repeat("e", 64)
	path := writeProjectFile(t, projectCLIDocument(`"previous_event_id":"`+previous+`"`))

	output, err := runWorkflowCLI("project", "archive", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous, "--archived-at", "1700000000")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeProject(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.ArchivedAt == nil || *payload.ArchivedAt != 1_700_000_000 {
		t.Fatalf("archived_at = %v", payload.ArchivedAt)
	}
	if payload.PreviousEventID != previous || payload.Name != "Roadmap" {
		t.Fatalf("the archive successor dropped state: %+v", payload)
	}

	// Archiving is terminal, so an already-archived document is refused before
	// anything is signed.
	archived := writeProjectFile(t, projectCLIDocument(`"previous_event_id":"`+previous+`","archived_at":1700000000`))
	output, err = runWorkflowCLI("project", "archive", archived, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous)
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
