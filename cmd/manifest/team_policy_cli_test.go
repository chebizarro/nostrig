package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/secretscan"
)

type teamPolicyCLIFixture struct {
	ownerKey     gonostr.SecretKey
	memberKey    gonostr.SecretKey
	owner        string
	member       string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	indexDB      string
}

func newTeamPolicyCLIFixture(t *testing.T) teamPolicyCLIFixture {
	t.Helper()
	var owner, member gonostr.SecretKey
	owner[31], member[31] = 41, 42
	f := teamPolicyCLIFixture{
		ownerKey: owner, memberKey: member,
		owner: owner.Public().Hex(), member: member.Public().Hex(),
		policyEvent: strings.Repeat("c", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	f.indexDB = filepath.Join(t.TempDir(), "index.db")
	f.seedIndex(t)
	t.Setenv("NOSTR_PRIVATE_KEY", owner.Hex())
	t.Setenv("MANIFEST_REPO_ADDR", f.repository)
	t.Setenv("MANIFEST_INDEX_DB", f.indexDB)
	t.Setenv("MANIFEST_RECIPIENT", member.Public().Hex())
	t.Setenv("NOSTR_RELAY", "wss://relay.example")
	return f
}

// seedIndex writes the organization, team, security, and grant projections a
// signing command reads before it builds parents and recipient sets.
func (f teamPolicyCLIFixture) seedIndex(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const generation = "live-v1"
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		organization, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
			Key:                  indexstore.OrganizationKey{Repository: f.repository, Coordinate: f.organization},
			ProjectionGeneration: generation,
			Organization: protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
				AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
				RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
			},
			EventID: strings.Repeat("1", 64), Author: f.owner, CreatedAt: 100,
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ReplaceOrganizationProjection(ctx, organization, 0); err != nil {
			return err
		}
		team, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
			Key: indexstore.TeamKey{Repository: f.repository, Coordinate: f.team}, ProjectionGeneration: generation,
			Team: protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
				AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
				Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
				Policy: f.policy, PolicyEventID: f.policyEvent,
			},
			HierarchyDepth: 1, EventID: strings.Repeat("2", 64), Author: f.owner, CreatedAt: 101,
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamProjection(ctx, team, 0); err != nil {
			return err
		}
		grant, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
			Key:                  indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: f.member},
			ProjectionGeneration: generation, GrantID: strings.Repeat("3", 64),
			State: protocol.RoleGrantActive, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
			RepositoryScopes: []string{f.repository}, MethodScopes: []string{"task/update"},
			DelegationDepth: 1, IssuedAt: 102, IssuedByEventID: strings.Repeat("3", 64),
			SecurityFrontier: []string{strings.Repeat("3", 64)}, Policy: f.policy, PolicyEventID: f.policyEvent,
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ReplaceRoleGrantProjection(ctx, grant, 0); err != nil {
			return err
		}
		security, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
			Key: indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team}, ProjectionGeneration: generation,
			Frontier: []string{strings.Repeat("3", 64)}, AppliedEventIDs: []string{strings.Repeat("3", 64)},
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamSecurityProjection(ctx, security, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, f.repository, generation, "")
	}); err != nil {
		t.Fatal(err)
	}
}

func runTeamPolicyCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}

func TestOrgPublishDryRunEnvelope(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("org", "publish", "--json", "--dry-run",
		"--id", "cascadia", "--display-name", "Cascadia",
		"--policy", f.policy, "--policy-event-id", f.policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	if envelope.Schema != orgResultSchema || envelope.Operation != "org-publish" || !envelope.DryRun {
		t.Fatalf("envelope=%#v", envelope)
	}
	if len(envelope.SubmittedEvidenceIDs) != 1 || envelope.Event == nil || len(envelope.Events) != 1 {
		t.Fatalf("envelope evidence=%#v", envelope)
	}
	// The submitted entity is a real signed event, not a plan of one.
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntityOrganization || envelope.Events[0].PubKey.Hex() != f.owner {
		t.Fatalf("entity=%#v signer=%s", entity, envelope.Events[0].PubKey.Hex())
	}
}

func TestTeamPublishPrivateRequiresEpochReference(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("team", "publish", "--json", "--dry-run",
		"--id", "fleet", "--display-name", "Fleet", "--organization", f.organization,
		"--visibility", "private", "--policy", f.policy, "--policy-event-id", f.policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}

	output, err = runTeamPolicyCLI("team", "publish", "--json", "--dry-run",
		"--id", "fleet", "--display-name", "Fleet", "--organization", f.organization,
		"--visibility", "private", "--epoch", "2", "--epoch-rotation-event-id", strings.Repeat("7", 64),
		"--policy", f.policy, "--policy-event-id", f.policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != teamResultSchema || len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.DecodeOrganizationTeam(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Visibility != protocol.VisibilityPrivate || payload.CurrentGroupKeyEpoch == nil || payload.CurrentGroupKeyEpoch.Epoch != 2 {
		t.Fatalf("payload=%#v", payload)
	}
}

// TestGrantIssueDryRunCarriesNoSecret is the CLI half of the item's acceptance
// criterion: a real signed operation, deterministic proof IDs, and no key.
func TestGrantIssueDryRunCarriesNoSecret(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("grant", "issue", "--json", "--dry-run",
		"--team", f.team, "--principal", f.member, "--role", "team-member",
		"--method-scope", "task/update", "--policy", f.policy, "--policy-event-id", f.policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	if envelope.Schema != grantResultSchema || envelope.Operation != "grant-issue" {
		t.Fatalf("envelope=%#v", envelope)
	}
	if len(envelope.Events) != 1 {
		t.Fatalf("events=%d, want the single signed operation", len(envelope.Events))
	}
	operation, err := protocol.ValidateOperationEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	if operation.Op != protocol.OpSecurityGrant || operation.Targets[0] != f.team {
		t.Fatalf("operation=%#v", operation)
	}
	// The operation names the indexed security frontier, so it extends the DAG
	// rather than branching from nothing.
	if len(operation.Parents) != 1 || operation.Parents[0] != strings.Repeat("3", 64) {
		t.Fatalf("parents=%v", operation.Parents)
	}
	// A grant issue emits no wrap, so every byte of this envelope was scanned
	// and nothing was exempted.
	if exempt := assertNoSecretMarkers(t, output, f); exempt != 0 {
		t.Fatalf("the secret scan exempted %d ciphertext fields; a grant issue emits none", exempt)
	}
}

// TestGrantIssueRefusesAliasMethodScope proves the registry-alias rule is
// enforced before anything is signed.
func TestGrantIssueRefusesAliasMethodScope(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("grant", "issue", "--json", "--dry-run",
		"--team", f.team, "--principal", f.member, "--role", "team-member",
		"--method-scope", "queue/dequeue", "--policy", f.policy, "--policy-event-id", f.policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d output=%s", err, commandErrorExitCode(err), output)
	}
	if !strings.Contains(err.Error(), "alias") {
		t.Fatalf("error does not name the reason: %v", err)
	}
}

func TestGrantIssueRefusesUngrantableRole(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	_, err := runTeamPolicyCLI("grant", "issue", "--json", "--dry-run",
		"--team", f.team, "--principal", f.member, "--role", "organization-owner",
		"--policy", f.policy, "--policy-event-id", f.policyEvent)
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v code=%d", err, commandErrorExitCode(err))
	}
}

// TestGrantRotateKeyDryRunNeverPrintsKeyMaterial proves the rotation path emits
// a commitment and gift wraps but never a key or an inner rumor.
func TestGrantRotateKeyDryRunNeverPrintsKeyMaterial(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("grant", "rotate-key", "--json", "--dry-run",
		"--team", f.team, "--reason", "manual-recovery",
		"--policy", f.policy, "--policy-event-id", f.policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	var result map[string]any
	if err := json.Unmarshal(envelope.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result["distribution_count"].(float64) != 1 || result["distribution_commitment"] == "" {
		t.Fatalf("result=%#v", result)
	}
	// One rotation plus one gift wrap; no inner distribution rumor anywhere.
	if len(envelope.Events) != 2 {
		t.Fatalf("events=%d, want the rotation and one gift wrap", len(envelope.Events))
	}
	for _, event := range envelope.Events {
		if operation, err := protocol.ValidateOperationEvent(event); err == nil {
			if operation.Op == protocol.OpSecurityKeyDistribute {
				t.Fatal("an inner key distribution reached CLI output")
			}
		}
	}
	// Two fields are exempt from the marker scan, and they are the SAME wrap
	// twice: once as events[1], and once escaped inside the request event's
	// JSON-RPC body, which submits the distribution events as parameters. Both
	// are exempt only because each was proved to be NIP-44 v2 ciphertext.
	//
	// Pinning the count keeps the exemption from silently widening -- a third
	// opaque blob is a change that has to be argued for -- and it is pinned at
	// two rather than one because that duplication is exactly what a scan of
	// the raw blob could not see: the ciphertext had two hiding places, so the
	// flake had two sources, not one.
	if exempt := assertNoSecretMarkers(t, output, f); exempt != 2 {
		t.Fatalf("the secret scan exempted %d ciphertext fields, want the one gift wrap "+
			"in both the events list and the request body", exempt)
	}
}

// TestGrantCheckReportsTheIndexedDecision covers the read path's exits.
func TestGrantCheckReportsTheIndexedDecision(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("grant", "check", "--json", "--signer", f.member, "--team", f.team)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if !strings.Contains(output, `"resolution":"allowed"`) {
		t.Fatalf("output=%s", output)
	}

	_, err = runTeamPolicyCLI("grant", "check", "--json", "--signer", strings.Repeat("f", 64), "--team", f.team)
	if commandErrorExitCode(err) != exitRejected {
		t.Fatalf("stranger err=%v code=%d", err, commandErrorExitCode(err))
	}

	// A method outside the grant's scope is a rejection, not an error.
	_, err = runTeamPolicyCLI("grant", "check", "--json", "--signer", f.member, "--team", f.team, "--method", "task/delete")
	if commandErrorExitCode(err) != exitRejected {
		t.Fatalf("out-of-scope err=%v code=%d", err, commandErrorExitCode(err))
	}
}

func TestTeamPolicyReadsAreDeterministicTSV(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	first, err := runTeamPolicyCLI("grant", "list", "--team", f.team)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, first)
	}
	second, err := runTeamPolicyCLI("grant", "list", "--team", f.team)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("grant list is not deterministic:\n%s\n%s", first, second)
	}
	if !strings.HasPrefix(first, "grant\t") {
		t.Fatalf("text output is not headed by the row kind: %q", first)
	}
	teams, err := runTeamPolicyCLI("team", "list")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, teams)
	}
	if !strings.HasPrefix(teams, "team\t") {
		t.Fatalf("team list output = %q", teams)
	}
	orgs, err := runTeamPolicyCLI("org", "list")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, orgs)
	}
	if !strings.HasPrefix(orgs, "org\t") {
		t.Fatalf("org list output = %q", orgs)
	}
}

// assertNoSecretMarkers scans CLI output for anything that must never leave the
// process: a signing key, a bunker reference, or a plaintext key field. It
// returns the number of ciphertext fields the scan exempted, so a caller can
// state how much of its own output was not read as text.
//
// The scan itself lives in internal/testsupport/secretscan, because the same
// assertion is made against the journaled mutation group in
// internal/taskfabric (TestGrantGroupSurvivesJournalRoundTrip) and both copies
// had the same defect: substring-scanning the raw blob reads NIP-44 ciphertext,
// and base64 eventually spells "nsec" by accident. What stays here is only what
// is local to this fixture -- which keys must not appear.
func assertNoSecretMarkers(t *testing.T, output string, f teamPolicyCLIFixture) int {
	t.Helper()
	return secretscan.Assert(t, []byte(output), secretMarkerValues(f))
}

// secretMarkerValues is the forbidden-value list, unchanged from the raw-blob
// scan. Only "nsec" could ever have collided with base64: 64 random hex
// characters will not recur, ":" is not a base64 character, and neither is "_".
func secretMarkerValues(f teamPolicyCLIFixture) []string {
	return []string{
		f.ownerKey.Hex(), f.memberKey.Hex(), "nsec", "bunker://",
		"private_key", "secret_key", "epoch_key",
	}
}

// TestTheRotationEnvelopeCarriesTheWrapTwice pins the shape that made the
// original flake worse than it looked, and that a fix touching only the events
// list would have half-cured.
//
// The rotation envelope carries the gift wrap in the events list AND again,
// escaped, inside the request event's JSON-RPC body, which submits the
// distribution events as parameters. Both copies are exempted from the marker
// scan, and both are exempted only on proof that they are NIP-44 ciphertext.
func TestTheRotationEnvelopeCarriesTheWrapTwice(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	output, err := runTeamPolicyCLI("grant", "rotate-key", "--json", "--dry-run",
		"--team", f.team, "--reason", "manual-recovery",
		"--policy", f.policy, "--policy-event-id", f.policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	result, err := secretscan.Scan([]byte(output), secretMarkerValues(f))
	if err != nil {
		t.Fatal(err)
	}
	if result.Opaque != 2 {
		t.Fatalf("opaque=%d, want the one gift wrap proved opaque in both the events "+
			"list and the request body", result.Opaque)
	}
}
