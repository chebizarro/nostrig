package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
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
// returns the number of ciphertext fields it proved opaque, so a caller can
// state how much of its own output was exempted from the marker scan.
//
// It walks the decoded JSON field by field rather than substring-scanning the
// raw blob, because the blob contains NIP-44 ciphertext and a substring scan of
// base64 is a coin flip rather than an assertion. "nsec" is four characters
// drawn from the base64 alphabet, and the scan lowercases first, so each
// position matches with probability (2/64)^4; across the ~5.5KB wrap the
// rotation emits that is roughly one false failure in three hundred runs, and
// it was measured at exactly that rate (5 in 1455, always inside the kind-1059
// content: "...OB+6nUCfNSECODut...", "...sfl5TZ+rnsECeKFv..."). The marker was
// never in the output in any meaningful sense. It was in the noise, and a test
// that fails on noise teaches an engineer to disbelieve it -- the worst thing a
// secret-leak assertion can teach.
//
// Exempting the ciphertext does not weaken the scan, because a leak cannot hide
// there: the ciphertext is proved opaque instead, which is the stronger claim.
// Every other field -- including the plaintext content of the operation event,
// which is where a leak would actually surface -- is scanned exactly as before.
func assertNoSecretMarkers(t *testing.T, output string, f teamPolicyCLIFixture) int {
	t.Helper()
	opaque, err := scanForSecretMarkers(output, secretMarkerValues(f))
	if err != nil {
		t.Fatalf("%v\noutput=%s", err, output)
	}
	return opaque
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

// scanForSecretMarkers is the assertion as a pure function, so its power can be
// tested directly with planted leaks instead of being taken on faith.
func scanForSecretMarkers(output string, values []string) (int, error) {
	var decoded any
	if err := json.Unmarshal([]byte(output), &decoded); err != nil {
		return 0, fmt.Errorf("CLI output is not JSON, so it cannot be scanned field by field: %w", err)
	}
	scan := &secretMarkerScan{values: values}
	if err := scan.walk("", decoded); err != nil {
		return 0, err
	}
	if scan.strings == 0 {
		return 0, fmt.Errorf("the secret scan visited no string fields, so it proved nothing about the output")
	}
	return scan.opaque, nil
}

type secretMarkerScan struct {
	values  []string
	strings int
	opaque  int
}

// forbiddenFieldName reports a JSON key that must never be emitted at all.
//
// "key" is matched exactly rather than by substring, because "pubkey" is a
// legitimate and required field -- which is why the raw-blob scan had to spell
// this marker `"key":`, punctuation and all, to avoid matching it.
func forbiddenFieldName(name string) bool {
	lowered := strings.ToLower(name)
	if lowered == "key" {
		return true
	}
	for _, forbidden := range []string{"private_key", "secret_key", "epoch_key"} {
		if strings.Contains(lowered, forbidden) {
			return true
		}
	}
	return false
}

func (s *secretMarkerScan) walk(path string, node any) error {
	switch value := node.(type) {
	case map[string]any:
		// A signed event is recognized structurally -- a kind beside a content
		// -- rather than by its position in the envelope, so a wrap nested
		// anywhere is still handled as a wrap.
		opaqueContent := false
		if kind, ok := value["kind"].(float64); ok {
			if _, hasContent := value["content"].(string); hasContent && encryptedEventKind(int(kind)) {
				opaqueContent = true
			}
		}
		for _, name := range sortedKeys(value) {
			if forbiddenFieldName(name) {
				return fmt.Errorf("CLI output carries forbidden field name %q at %s", name, path)
			}
			child := path + "." + name
			if opaqueContent && name == "content" {
				if err := s.assertOpaqueCiphertext(child, value[name].(string)); err != nil {
					return err
				}
				continue
			}
			if err := s.walk(child, value[name]); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range value {
			if err := s.walk(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case string:
		// A string that is itself a JSON document is walked as structure, not
		// scanned as text. The envelope carries the request event's JSON-RPC
		// body this way, and that body embeds the very same gift wrap that
		// travels in events[] -- so the ciphertext appears twice, and scanning
		// this string as an opaque blob would reintroduce the flake by the back
		// door. Recursing also means a marker hidden anywhere in the embedded
		// document is still found, at its own field, with its own path.
		if nested, ok := decodeNestedJSON(value); ok {
			return s.walk(path+"(json)", nested)
		}
		s.strings++
		lowered := strings.ToLower(value)
		for _, marker := range s.values {
			if strings.Contains(lowered, strings.ToLower(marker)) {
				return fmt.Errorf("CLI output contains forbidden marker %q at %s", marker, path)
			}
		}
	}
	return nil
}

// decodeNestedJSON reports a string whose content is a JSON object or array.
//
// Only those two are treated as structure. A bare JSON scalar -- "123", "true",
// or any quoted string -- carries no fields to walk, so it stays a value and is
// scanned as one.
func decodeNestedJSON(value string) (any, bool) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var nested any
	if err := json.Unmarshal([]byte(trimmed), &nested); err != nil {
		return nil, false
	}
	switch nested.(type) {
	case map[string]any, []any:
		return nested, true
	}
	return nil, false
}

// encryptedEventKind names the kinds whose content is ciphertext by
// construction. Nothing else is exempt from the marker scan.
func encryptedEventKind(kind int) bool {
	return kind == protocol.KindGiftWrap || kind == nip59SealKind
}

// nip59SealKind is the NIP-59 seal. A seal only ever travels inside a wrap, so
// it should not reach CLI output at all; it is named here so that if one ever
// did, its content would be held to the same opacity proof rather than scanned
// as though it were plaintext.
const nip59SealKind = 13

// assertOpaqueCiphertext proves a field exempted from the marker scan really is
// ciphertext, which is what makes exempting it safe.
//
// This is strictly stronger than scanning it for a handful of literal markers:
// it refuses any content that is not framed as NIP-44 v2, so a regression that
// emitted the group key -- or the inner rumor, or anything else in the clear --
// fails here whether or not the leaked bytes happened to spell a marker.
// Plaintext cannot pass: the operation event this same command emits carries
// JSON in its content, and "{" is not a base64 character.
func (s *secretMarkerScan) assertOpaqueCiphertext(path, content string) error {
	raw, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return fmt.Errorf("%s is exempt from the marker scan only because it must be NIP-44 "+
			"ciphertext, but it does not decode as base64: %w", path, err)
	}
	// NIP-44 v2 frames a payload as version(1) || nonce(32) || ciphertext || mac(32),
	// and the ciphertext covers at least a two-byte length prefix.
	const version, nonce, mac = 1, 32, 32
	if len(raw) < version+nonce+2+mac {
		return fmt.Errorf("%s is too short to be a NIP-44 payload at %d bytes", path, len(raw))
	}
	if raw[0] != 2 {
		return fmt.Errorf("%s must be NIP-44 v2 ciphertext, but its version byte is %d -- "+
			"content that is not encrypted is not exempt from the secret scan", path, raw[0])
	}
	s.opaque++
	return nil
}

func sortedKeys(m map[string]any) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestTheSecretScanStillCatchesALeak is the negative control for the flake fix.
//
// Narrowing an assertion to stop it failing at random is only legitimate if it
// still fails on the thing it exists to catch, so every leak the raw-blob scan
// would have caught is planted here and required to fail -- including one
// planted inside a gift wrap's content, the single field the new scan exempts.
func TestTheSecretScanStillCatchesALeak(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	wrap := func(content string) string {
		return `{"schema":"s","events":[{"kind":1059,"content":` + strconv.Quote(content) + `}]}`
	}
	for _, tc := range []struct {
		name, output, want string
	}{
		{"secret key in a value", `{"events":[{"kind":1900,"content":"` + f.ownerKey.Hex() + `"}]}`, "forbidden marker"},
		{"nsec in plaintext content", `{"events":[{"kind":1900,"content":"nsec1abc"}]}`, "forbidden marker"},
		{"bunker reference", `{"signer":"bunker://relay/pubkey"}`, "forbidden marker"},
		{"key field name", `{"result":{"key":"anything"}}`, "forbidden field name"},
		{"epoch key field name", `{"result":{"epoch_key":"x"}}`, "forbidden field name"},
		{"nested in an array", `{"events":[{"kind":1900,"tags":[["p","nsec1abc"]]}]}`, "forbidden marker"},
		// The exemption must not become a hiding place. Plaintext in a wrap's
		// content fails the opacity proof even though it is never marker-scanned.
		{"plaintext hidden in a wrap", wrap(`{"epoch_key":"deadbeef"}`), "does not decode as base64"},
		// Base64 of plaintext decodes cleanly but is not NIP-44 framed.
		{"base64 plaintext in a wrap", wrap(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("leak", 32)))), "version byte"},
		{"empty wrap content", wrap(""), "too short"},
		// The request event embeds a JSON-RPC body as a string. A leak in there
		// is a leak, and walking into it is what stops the embedded copy of the
		// wrap from being scanned as text.
		{
			"marker inside an embedded JSON body",
			`{"event":{"kind":25910,"content":"{\"params\":{\"signer\":\"bunker://relay/x\"}}"}}`,
			"forbidden marker",
		},
		{
			"forbidden field inside an embedded JSON body",
			`{"event":{"kind":25910,"content":"{\"params\":{\"epoch_key\":\"x\"}}"}}`,
			"forbidden field name",
		},
		{
			"plaintext wrap nested in an embedded JSON body",
			`{"event":{"kind":25910,"content":"{\"params\":{\"distribution_events\":[{\"kind\":1059,\"content\":\"plain\"}]}}"}}`,
			// Reported against the full nested path --
			// .event.content(json).params.distribution_events[0].content -- so a
			// failure names the hiding place rather than just the envelope.
			"does not decode as base64",
		},
		{"not JSON at all", "totally not json", "not JSON"},
		{"no strings to scan", `{"count":1}`, "proved nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := scanForSecretMarkers(tc.output, secretMarkerValues(f))
			if err == nil {
				t.Fatalf("the secret scan accepted output it must refuse: %s", tc.output)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal does not name the reason %q: %v", tc.want, err)
			}
		})
	}
}

// TestTheSecretScanAcceptsRealCiphertext pins the other half: the scan must NOT
// fail on a real wrap, including one whose base64 happens to spell a marker.
// This is the flake itself, reproduced deterministically.
func TestTheSecretScanAcceptsRealCiphertext(t *testing.T) {
	f := newTeamPolicyCLIFixture(t)
	// A NIP-44 v2 payload whose base64 contains "NSEC" -- exactly the accident
	// that failed the old scan roughly once in three hundred runs.
	payload := make([]byte, 1+32+2+32)
	payload[0] = 2
	content := base64.StdEncoding.EncodeToString(payload)
	spelled := content[:8] + "NSEC" + content[12:]
	raw, err := base64.StdEncoding.DecodeString(spelled)
	if err != nil || raw[0] != 2 {
		t.Fatalf("the constructed wrap is not a NIP-44 v2 payload: err=%v", err)
	}
	if !strings.Contains(strings.ToLower(spelled), "nsec") {
		t.Fatal("the constructed ciphertext does not reproduce the collision")
	}
	// The wrap is placed in BOTH the shapes the real envelope uses: the events
	// list, and escaped inside the request event's JSON-RPC body. The second is
	// the site the raw-blob scan hid, and it must be exempted on the same proof
	// rather than scanned as text.
	body := `{"params":{"distribution_events":[{"kind":1059,"content":` + strconv.Quote(spelled) + `}]}}`
	output := `{"schema":"s","event":{"kind":25910,"content":` + strconv.Quote(body) + `},` +
		`"events":[{"kind":1059,"content":` + strconv.Quote(spelled) + `}]}`
	opaque, err := scanForSecretMarkers(output, secretMarkerValues(f))
	if err != nil {
		t.Fatalf("the secret scan failed on ciphertext that merely spells a marker: %v", err)
	}
	if opaque != 2 {
		t.Fatalf("opaque=%d, want both copies of the wrap proved opaque", opaque)
	}
}
