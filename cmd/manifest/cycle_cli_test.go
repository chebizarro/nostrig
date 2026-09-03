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

func cycleCLISigner(t *testing.T) gonostr.SecretKey {
	t.Helper()
	var signer gonostr.SecretKey
	signer[31] = 53
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	t.Setenv("MANIFEST_RECIPIENT", signer.Public().Hex())
	return signer
}

func cycleCLIFixture(t *testing.T, signer gonostr.SecretKey) (repository, policy, policyEvent, team string) {
	t.Helper()
	author := signer.Public().Hex()
	repository = "30617:" + author + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, author, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if team, err = protocol.EntityCoordinate(protocol.EntityTeam, author, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + author + ":" + policyD, strings.Repeat("c", 64), team
}

func writeCycleFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cycle.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// cycleCLIDocument is the minimum a caller has to write. Everything the CLI can
// derive -- schema, action, creator, and the stable coordinate -- is absent on
// purpose, because that is the path most authors will take.
func cycleCLIDocument(extra string) string {
	body := `{"id":"c-2026-01","name":"Cycle 1","sequence":1,"time_zone":"America/Vancouver",` +
		`"start_date":"2026-01-05","end_date":"2026-01-19","cooldown_days":2,` +
		`"rollover_policy":"unfinished","auto_assignment":"on-enter-started"`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func TestCycleValidateCLIFillsPinsAndCanonicalizes(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(""))
	output, err := runWorkflowCLI("cycle", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope cycleValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	want, err := protocol.CycleCoordinate(signer.Public().Hex(), repository, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	if !envelope.Valid || envelope.Coordinate != want || envelope.Scope != repository {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.Action != string(protocol.CycleActionCreate) || envelope.DurationDays != 14 || envelope.Closed {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.Phase != string(protocol.CyclePhaseUpcoming) && envelope.Phase != string(protocol.CyclePhasePast) &&
		envelope.Phase != string(protocol.CyclePhaseCurrent) {
		t.Fatalf("phase=%q", envelope.Phase)
	}
}

// A team cycle is scoped to its team coordinate, which is the address a
// relay-direct reader queries it at.
func TestCycleValidateCLIScopesATeamCycleAtItsTeam(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, team := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(""))
	output, err := runWorkflowCLI("cycle", "validate", path, "--json",
		"--repo-addr", repository, "--team", team, "--policy", policy,
		"--policy-event-id", policyEvent, "--author", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope cycleValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	want, err := protocol.CycleCoordinate(signer.Public().Hex(), team, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Scope != team || envelope.Coordinate != want {
		t.Fatalf("envelope=%#v", envelope)
	}
}

func TestCycleValidateCLIRefusesInvalidAndDisagreeingDocuments(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	author := signer.Public().Hex()

	for name, document := range map[string]string{
		"unknown rollover policy": cycleCLIDocument(`"rollover_policy":"carry"`),
		"unknown assignment rule": cycleCLIDocument(`"auto_assignment":"on-close"`),
		"six-day timebox":         cycleCLIDocument(`"end_date":"2026-01-11"`),
		"nine-week timebox":       cycleCLIDocument(`"end_date":"2026-03-09"`),
		"local zone":              cycleCLIDocument(`"time_zone":"Local"`),
		"loose date":              cycleCLIDocument(`"start_date":"2026-1-05"`),
		"cooldown too long":       cycleCLIDocument(`"cooldown_days":29`),
		"unknown field":           cycleCLIDocument(`"velocity":7`),
		"uppercase id":            `{"id":"C-2026-01","name":"Cycle 1","sequence":1,"time_zone":"UTC","start_date":"2026-01-05","end_date":"2026-01-19","rollover_policy":"none","auto_assignment":"disabled"}`,
		"first cycle with a predecessor": cycleCLIDocument(
			`"predecessor_cycle":"30910:` + author + `:cycle:x:y","predecessor_event_id":"` + strings.Repeat("e", 64) + `"`),
	} {
		t.Run(name, func(t *testing.T) {
			path := writeCycleFile(t, document)
			output, err := runWorkflowCLI("cycle", "validate", path, "--json",
				"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent, "--author", author)
			if commandErrorExitCode(err) != exitConflict {
				t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
			}
			var envelope cycleValidationEnvelope
			if err := json.Unmarshal([]byte(output), &envelope); err != nil {
				t.Fatalf("output=%s err=%v", output, err)
			}
			if envelope.Valid || envelope.Error == "" {
				t.Fatalf("envelope=%#v", envelope)
			}
		})
	}
}

// A flag fills an absent field; it never overrides one the file states, so a
// signed cycle always says what its author wrote.
func TestCycleCLIFlagsNeverOverrideTheDocument(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, team := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(`"time_zone":"UTC"`))
	output, err := runWorkflowCLI("cycle", "validate", path, "--json",
		"--repo-addr", repository, "--team", team, "--policy", policy,
		"--policy-event-id", policyEvent, "--time-zone", "America/Vancouver",
		"--author", signer.Public().Hex())
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output, "disagrees with the flag") {
		t.Fatalf("output=%s", output)
	}
}

// The command names the transition, so a document claiming another action is
// refused rather than published under the wrong authority.
func TestCycleCLIRefusesADocumentThatNamesAnotherAction(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(`"action":"close"`))
	output, err := runWorkflowCLI("cycle", "create", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "disagrees with this command") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// A dry-run create signs the canonical entity and submits nothing. The signed
// bytes are what a service would republish, so this is where the CLI's
// canonicalization is proven rather than assumed.
func TestCycleCreateCLIDryRunSignsTheCanonicalEntity(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, team := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(""))

	output, err := runWorkflowCLI("cycle", "create", path, "--json", "--dry-run",
		"--repo-addr", repository, "--team", team, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != cycleResultSchema || !envelope.DryRun || len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	entityEvent := envelope.Events[0]
	entity, err := protocol.ValidateCollaborationEntityEvent(entityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntityCycle || entity.Scope != team || entity.ID != "c-2026-01" {
		t.Fatalf("entity identity = %s/%s/%s", entity.Type, entity.Scope, entity.ID)
	}
	payload, err := protocol.DecodeCycle(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Creator != signer.Public().Hex() {
		t.Fatalf("creator = %s, want the signer", payload.Creator)
	}
	want, err := protocol.CycleCoordinate(signer.Public().Hex(), team, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	if payload.CycleCoordinate != want || payload.Action != protocol.CycleActionCreate {
		t.Fatalf("payload identity = %s/%s", payload.CycleCoordinate, payload.Action)
	}
	if entityEvent.PubKey.Hex() != signer.Public().Hex() {
		t.Fatalf("the cycle must be signed by the caller, got %s", entityEvent.PubKey.Hex())
	}
	if len(envelope.SubmittedEvidenceIDs) != 1 || envelope.SubmittedEvidenceIDs[0] != entityEvent.ID.Hex() {
		t.Fatalf("evidence=%v", envelope.SubmittedEvidenceIDs)
	}
	// The relay query a direct client would run is exactly this entity's
	// kind, topic, and scope address.
	if got := entityEvent.Tags.FindWithValue("t", protocol.EntityCycle.Topic()); got == nil {
		t.Fatalf("the cycle carries no %q topic", protocol.EntityCycle.Topic())
	}
	if got := entityEvent.Tags.FindWithValue("a", team); got == nil {
		t.Fatal("the cycle is not addressed at its team scope")
	}
}

func TestCycleUpdateCLIRequiresACompareAndSwapToken(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(`"previous_event_id":"`+strings.Repeat("e", 64)+`"`))

	output, err := runWorkflowCLI("cycle", "update", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(output+errorText(err), "expected-event-id") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// A successor keeps the root coordinate and carries its lineage, and the update
// path signs it unchanged.
func TestCycleUpdateCLISignsASuccessorRevision(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	previous := strings.Repeat("e", 64)
	path := writeCycleFile(t, cycleCLIDocument(`"previous_event_id":"`+previous+`","capacity_points":40`))

	output, err := runWorkflowCLI("cycle", "update", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeCycle(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Action != protocol.CycleActionUpdate || payload.PreviousEventID != previous {
		t.Fatalf("payload = %s/%s", payload.Action, payload.PreviousEventID)
	}
	if payload.CapacityPoints == nil || *payload.CapacityPoints != 40 {
		t.Fatalf("capacity = %v", payload.CapacityPoints)
	}
}

// The non-JSON row is stable and positional, because scripts read it that way.
func TestCycleCLITextRowIsStableAndPositional(t *testing.T) {
	signer := cycleCLISigner(t)
	repository, policy, policyEvent, _ := cycleCLIFixture(t, signer)
	path := writeCycleFile(t, cycleCLIDocument(""))
	output, err := runWorkflowCLI("cycle", "validate", path,
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	// Only the line ending is trimmed: the trailing completeness column is empty
	// for a local validation, and a trimmed row would hide that the column exists
	// at all.
	fields := strings.Split(strings.TrimSuffix(output, "\n"), "\t")
	if len(fields) != 9 || fields[0] != "cycle" {
		t.Fatalf("row=%q fields=%d", output, len(fields))
	}
	if fields[3] != "1" || fields[4] != "2026-01-05" || fields[5] != "2026-01-19" || fields[6] != "America/Vancouver" {
		t.Fatalf("row=%q", output)
	}
}

// A listing needs a repository and refuses a negative limit before it builds a
// command nobody could answer.
func TestCycleListCLIValidatesItsArguments(t *testing.T) {
	cycleCLISigner(t)
	t.Setenv("MANIFEST_REPO_ADDR", "")
	output, err := runWorkflowCLI("cycle", "list", "--json")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
}
