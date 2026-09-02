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

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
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

// seedProjectProjection writes projected projects into the fixture's index so
// the local read commands answer from real projection rows.
func seedProjectProjection(t *testing.T, f teamPolicyCLIFixture, completeness indexstore.Completeness) (coordinate, archivedCoordinate, eventID string) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const generation = "live-v1"
	// Event IDs are lowercase hex, so they come from an explicit hex seed
	// rather than from the project id.
	build := func(id, eventSeed string, archived bool, rank int64) indexstore.ProjectRecord {
		payload := protocol.ProjectV1{
			Schema: protocol.SchemaProjectV1, Variant: protocol.ProjectVariantProject, ID: id,
			Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
			Name: "Project " + id, Owner: f.owner,
			Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
			RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
			RoadmapRank:  rank,
		}
		payload.ProjectCoordinate, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, id)
		if err != nil {
			t.Fatal(err)
		}
		if archived {
			at := int64(1_700_000_500)
			payload.ArchivedAt = &at
		}
		key, keyErr := indexstore.ProjectKeyForCoordinate(payload.ProjectCoordinate)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		record, recordErr := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
			Key: key, ProjectionGeneration: generation, Project: payload,
			EventID: strings.Repeat(eventSeed, 64), Author: f.owner, CreatedAt: 1_700_000_000,
			Completeness: completeness,
		})
		if recordErr != nil {
			t.Fatal(recordErr)
		}
		return record
	}
	live, archived := build("roadmap", "a", false, 100), build("sunset", "b", true, 200)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, record := range []indexstore.ProjectRecord{live, archived} {
			if err := tx.PutProjectRevision(ctx, record); err != nil {
				return err
			}
			if _, err := tx.ReplaceProjectProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return live.Coordinate, archived.Coordinate, live.EventID
}

// project get answers from the local index and reports the evidence its answer
// rests on, so a caller can tell a settled project from a qualified one.
func TestProjectGetCLIReadsTheLocalProjection(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, eventID := seedProjectProjection(t, f, indexstore.CompletenessComplete)

	output, err := runWorkflowCLI("project", "get", coordinate, "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope projectReadEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if !envelope.Found || envelope.Coordinate != coordinate || envelope.EventID != eventID {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.Health != protocol.ProjectHealthOnTrack {
		t.Fatalf("health = %q, want the signed seed when no update exists", envelope.Health)
	}

	// A coordinate nothing projects is not-found, which is a different exit
	// from evidence that has not settled.
	missing, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "absent")
	if err != nil {
		t.Fatal(err)
	}
	output, err = runWorkflowCLI("project", "get", missing, "--json")
	if commandErrorExitCode(err) != exitNotFound {
		t.Fatalf("absent project code=%d err=%v output=%s", commandErrorExitCode(err), err, output)
	}
}

// Qualified evidence exits 7 unless the caller accepted it, which is the same
// contract every other indexed read honours.
func TestProjectGetCLIQualifiesIncompleteEvidence(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, _ := seedProjectProjection(t, f, indexstore.CompletenessPendingParents)

	output, err := runWorkflowCLI("project", "get", coordinate, "--json")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("code=%d err=%v output=%s", commandErrorExitCode(err), err, output)
	}
	if _, err := runWorkflowCLI("project", "get", coordinate, "--json", "--allow-incomplete"); err != nil {
		t.Fatalf("an explicitly accepted qualification still failed: %v", err)
	}
}

// A listing excludes archived projects by default and admits them explicitly.
func TestProjectListCLIExcludesArchivedByDefault(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, archivedCoordinate, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)

	output, err := runWorkflowCLI("project", "list", "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope projectListEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Projects) != 1 || envelope.Projects[0].Coordinate != coordinate {
		t.Fatalf("default listing=%#v", envelope.Projects)
	}

	output, err = runWorkflowCLI("project", "list", "--json", "--include-archived")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Projects) != 2 {
		t.Fatalf("archived listing=%#v", envelope.Projects)
	}
	found := false
	for _, entry := range envelope.Projects {
		if entry.Coordinate == archivedCoordinate {
			found = true
		}
	}
	if !found {
		t.Fatal("the archived project was still excluded")
	}

	// The initiative listing fixes its variant, so a repository holding only
	// projects lists nothing rather than listing them as initiatives.
	output, err = runWorkflowCLI("initiative", "list", "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Projects) != 0 {
		t.Fatalf("initiative listing returned projects: %#v", envelope.Projects)
	}
}

// seedProjectMembership writes a task projection naming a project so the graph
// reads real membership rather than an empty repository.
func seedProjectMembership(t *testing.T, f teamPolicyCLIFixture, coordinate string) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const generation = "live-v1"
	checkpoint, err := json.Marshal(map[string]any{
		"schema": protocol.SchemaTaskCheckpointV3,
		"task": map[string]any{
			"id": "task-1", "repository": f.repository, "title": "Task one",
			"status": "done", "status_category": string(protocol.StatusCompleted),
			"project_ids": []string{coordinate},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: f.repository, TaskID: "task-1"}, ProjectionGeneration: generation,
		CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceTaskProjection(ctx, record, 0)
		return e
	}); err != nil {
		t.Fatal(err)
	}
}

// seedProjectCoverage records settled relay coverage. Without it a graph is
// correctly non-authoritative: a workspace that never synced cannot claim a
// complete rollup, and that fail-closed default is itself worth exercising.
func seedProjectCoverage(t *testing.T, f teamPolicyCLIFixture) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key: indexstore.CursorKey{
				Repository: f.repository, Relay: "wss://relay.example",
				Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("d", 64),
			},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ScanGeneration: "scan-1", ObservedAt: time.Unix(1_700_000_000, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// A graph over a workspace with no proven relay coverage is never authoritative.
func TestProjectRollupCLIRefusesUnprovenCoverage(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)
	seedProjectMembership(t, f, coordinate)

	output, err := runWorkflowCLI("project", "rollup", coordinate, "--json")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("code=%d err=%v output=%s", commandErrorExitCode(err), err, output)
	}
	if _, err := runWorkflowCLI("project", "rollup", coordinate, "--json", "--allow-incomplete"); err != nil {
		t.Fatalf("an explicitly accepted qualification still failed: %v", err)
	}
}

// roadmap list answers from the local graph in deterministic order and reports
// the evidence the order rests on.
func TestRoadmapListCLIOrdersAndQualifies(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, archived, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)
	seedProjectCoverage(t, f)

	output, err := runWorkflowCLI("roadmap", "list", "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope roadmapListEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if len(envelope.Entries) != 1 || envelope.Entries[0].Coordinate != coordinate {
		t.Fatalf("entries = %#v", envelope.Entries)
	}
	if envelope.Entries[0].Scope != f.repository {
		t.Fatalf("scope = %q, want the repository", envelope.Entries[0].Scope)
	}
	if !envelope.Proof.Authoritative {
		t.Fatalf("proof = %#v gaps = %#v", envelope.Proof, envelope.Gaps)
	}

	// Archived entries are excluded by default and admitted explicitly, and the
	// order is by rank so the archived project comes second.
	output, err = runWorkflowCLI("roadmap", "list", "--json", "--include-archived")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Entries) != 2 || envelope.Entries[1].Coordinate != archived {
		t.Fatalf("archived roadmap = %#v", envelope.Entries)
	}
}

// A rollup counts the tasks that named the project, and reports progress in
// parts per million so two readers agree without rounding.
func TestProjectRollupCLIComputesProgress(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)
	seedProjectMembership(t, f, coordinate)
	seedProjectCoverage(t, f)

	output, err := runWorkflowCLI("project", "rollup", coordinate, "--json")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope projectRollupEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Rollup.Tasks.TotalCount != 1 || envelope.Rollup.Tasks.CompletedNumerator != 1 {
		t.Fatalf("rollup = %#v", envelope.Rollup.Tasks)
	}
	if envelope.Rollup.Tasks.ProgressPPM != 1_000_000 {
		t.Fatalf("progress = %d ppm", envelope.Rollup.Tasks.ProgressPPM)
	}
	if !envelope.Rollup.Proof.Authoritative {
		t.Fatalf("proof = %#v gaps = %#v", envelope.Rollup.Proof, envelope.Rollup.Gaps)
	}
}

// A membership command requires the task's own base revision: two people moving
// one task at once must conflict on the task, not silently both win.
func TestProjectMembershipCLIRequiresATaskRevision(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)

	for _, command := range []string{"add-task", "remove-task"} {
		output, err := runWorkflowCLI("project", command, coordinate, "task-1", "--json", "--dry-run")
		if commandErrorExitCode(err) != exitUsage {
			t.Fatalf("%s code=%d err=%v output=%s", command, commandErrorExitCode(err), err, output)
		}
		if !strings.Contains(output+errorText(err), "base-event-id") {
			t.Fatalf("%s did not name the missing revision: %s %v", command, output, err)
		}
	}
}

// A health update is signed against the project's current revision and health
// frontier, both read locally before signing.
func TestProjectHealthAddCLISignsAgainstTheCurrentFrontier(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	coordinate, _, eventID := seedProjectProjection(t, f, indexstore.CompletenessComplete)

	output, err := runWorkflowCLI("project", "health", "add", coordinate, "at-risk",
		"--narrative", "integration slipped a week", "--json", "--dry-run")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if len(envelope.Events) != 1 {
		t.Fatalf("envelope = %#v", envelope)
	}
	operation, err := protocol.ValidateOperationEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeProjectHealthAppend(*operation, int64(envelope.Events[0].CreatedAt))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Project != coordinate || payload.ProjectEventID != eventID {
		t.Fatalf("payload = %#v", payload)
	}
	if payload.Health != protocol.ProjectHealthAtRisk || payload.Narrative != "integration slipped a week" {
		t.Fatalf("payload = %#v", payload)
	}
	// No update exists yet, so the frontier is empty and its digest is the
	// empty-frontier digest.
	if payload.PreviousFrontierDigest != protocol.FrontierDigest(nil) {
		t.Fatalf("frontier digest = %s", payload.PreviousFrontierDigest)
	}

	// A health change nobody explained is a colour nobody can act on.
	output, err = runWorkflowCLI("project", "health", "add", coordinate, "at-risk", "--json", "--dry-run")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("missing narrative code=%d output=%s", commandErrorExitCode(err), output)
	}
	output, err = runWorkflowCLI("project", "health", "add", coordinate, "green",
		"--narrative", "x", "--json", "--dry-run")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("unknown health code=%d output=%s", commandErrorExitCode(err), output)
	}
}
