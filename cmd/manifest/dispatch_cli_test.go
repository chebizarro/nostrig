package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// seedIncompleteSwarmCoverage degrades the fixture's coverage so the validator
// reports evidence the reader does not fully have.
func seedIncompleteSwarmCoverage(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := indexstore.CursorKey{Repository: cliDependencyRepository, Relay: "wss://relay.example",
		Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessPendingParents, ScanGeneration: "generation",
			ObservedAt: time.Unix(3, 0).UTC()})
	}); err != nil {
		t.Fatal(err)
	}
}

func dispatchClaimIDs(claims []dependency.DispatchClaim) []string {
	out := make([]string, 0, len(claims))
	for _, claim := range claims {
		out = append(out, claim.TaskID)
	}
	return out
}

func dispatchExclusionCode(t *testing.T, plan dependency.DispatchPlan, taskID string) dependency.DispatchExclusionCode {
	t.Helper()
	for _, excluded := range plan.Excluded {
		if excluded.TaskID == taskID {
			return excluded.Code
		}
	}
	t.Fatalf("task %q is neither claimed nor excluded", taskID)
	return ""
}

// The whole story over the real index, the real dependency policy, and the
// unchanged validator: of three subgraph nodes, exactly one is work the caller
// may take, and the other two are refused with a reason that says why.
func TestDispatchPlanCLIClaimsOnlyTheReadyLeaf(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("dispatch", "plan", "bd-a1b2c3d4", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if err != nil {
		t.Fatalf("dispatch plan: %v\n%s", err, output)
	}
	var envelope dispatchPlanEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode: %v\n%s", err, output)
	}
	if envelope.Schema != dispatchPlanSchema {
		t.Fatalf("schema = %q", envelope.Schema)
	}
	if got := dispatchClaimIDs(envelope.Claims); !reflect.DeepEqual(got, []string{"blocked-open"}) {
		t.Fatalf("claims = %v, want only the ready leaf", got)
	}
	if envelope.Claims[0].BaseEventID == "" {
		t.Fatal("a planned claim without a compare-and-swap basis could act on a snapshot it never read")
	}
	// The epic is ready by the readiness engine's reckoning, and is still not
	// claimed: a node with children is a container, not a unit of work.
	if code := dispatchExclusionCode(t, envelope.DispatchPlan, "blocked"); code != dependency.DispatchStructuralContainer {
		t.Fatalf("epic exclusion = %q, want %q", code, dependency.DispatchStructuralContainer)
	}
	// The completed task is not dispatch's business, and the readiness engine
	// is what says so.
	if code := dispatchExclusionCode(t, envelope.DispatchPlan, "blocked-done"); code != dependency.DispatchNotReady {
		t.Fatalf("completed-task exclusion = %q, want %q", code, dependency.DispatchNotReady)
	}
	// Evidence a reader needs to recompute the plan rides along.
	if envelope.GenerationID != "generation" || envelope.SnapshotToken == "" || envelope.PolicyRevision == "" ||
		envelope.HierarchyDigest == "" || envelope.RootTaskID != "blocked" || envelope.Completeness != "complete" {
		t.Fatalf("plan must republish the validator's evidence: %#v", envelope.DispatchPlan)
	}
}

// A cyclic subgraph has no waves at all, so dispatch refuses the whole plan
// rather than reporting an empty one as success.
func TestDispatchPlanCLIRefusesACyclicSubgraph(t *testing.T) {
	path := seedSwarmCLIIndex(t, true)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("dispatch", "plan", "root", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("exit = %d err = %v", commandErrorExitCode(err), err)
	}
	if strings.Contains(output, "claim\t") || strings.Contains(output, "\"claims\"") {
		t.Fatalf("a refused plan must publish no claim: %s", output)
	}
}

// Incomplete evidence is a different operator problem from an invalid graph:
// one waits for the index, the other fixes the graph. Both refuse, and dispatch
// says which it is.
func TestDispatchPlanCLIRefusesIncompleteEvidence(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	seedIncompleteSwarmCoverage(t, path)
	output, err := runSwarmCLI("dispatch", "plan", "blocked", "--json", "--repo-addr",
		cliDependencyRepository, "--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("exit = %d err = %v\n%s", commandErrorExitCode(err), err, output)
	}
	if strings.Contains(output, "\"claims\"") {
		t.Fatalf("dispatch acted on incomplete evidence: %s", output)
	}
}

// `swarm validate` offers --allow-incomplete because it only reports, and a
// reader can see the qualification. Dispatch acts, and a signed claim carries
// no qualification -- so the allowance is not merely ignored, it is not
// offered. A registered flag the command must disregard is surface with nothing
// behind it, which is the same defect as a method with nothing behind it.
func TestDispatchOffersNoAllowanceToActOnPartialEvidence(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	seedIncompleteSwarmCoverage(t, path)
	for _, verb := range []string{"plan", "run"} {
		output, err := runSwarmCLI("dispatch", verb, "blocked", "--json", "--allow-incomplete", "--repo-addr",
			cliDependencyRepository, "--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
		if err == nil {
			t.Fatalf("dispatch %s accepted --allow-incomplete: %s", verb, output)
		}
		if !strings.Contains(err.Error(), "unknown flag") {
			t.Fatalf("dispatch %s must not register --allow-incomplete at all, got: %v", verb, err)
		}
	}
	// `swarm validate` still offers it, so the absence above is a decision
	// about dispatch and not an accidental loss of the reporting allowance.
	if _, err := runSwarmCLI("swarm", "validate", "blocked", "--json", "--allow-incomplete", "--repo-addr",
		cliDependencyRepository, "--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z"); err != nil {
		t.Fatalf("swarm validate lost its qualified-incomplete allowance: %v", err)
	}
}

// The evaluation instant is an input, not a clock reading. That is what makes a
// rerun, a replay, a second operator and a relay-direct client compute the same
// plan, so an omitted instant is a usage error rather than a silent "now".
func TestDispatchRequiresAnExplicitInstant(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	for _, verb := range []string{"plan", "run"} {
		_, err := runSwarmCLI("dispatch", verb, "blocked", "--json", "--repo-addr", cliDependencyRepository,
			"--index-db", path, "--dependency-policy", policy)
		if commandErrorExitCode(err) != exitUsage {
			t.Fatalf("dispatch %s without --at: exit = %d err = %v", verb, commandErrorExitCode(err), err)
		}
	}
}

func TestDispatchRefusesABoundOutsideTheFrozenRange(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	_, err := runSwarmCLI("dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z",
		"--max", fmt.Sprint(dependency.MaxDispatchMax+1))
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("exit = %d err = %v", commandErrorExitCode(err), err)
	}
}

// `dispatch plan` and `dispatch run --dry-run` go through one planner, so an
// operator can diff the two and see that they agree about what would be
// claimed. If they could disagree, the read-only preview would be worthless.
func TestDispatchRunDryRunAgreesWithPlan(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	shared := []string{"blocked", "--json", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z"}

	planned, err := runSwarmCLI(append([]string{"dispatch", "plan"}, shared...)...)
	if err != nil {
		t.Fatalf("dispatch plan: %v\n%s", err, planned)
	}
	var planEnvelope dispatchPlanEnvelope
	if err := json.Unmarshal([]byte(planned), &planEnvelope); err != nil {
		t.Fatal(err)
	}

	dry, err := runSwarmCLI(append([]string{"dispatch", "run"}, append(shared,
		"--dry-run", "--recipient", strings.Repeat("2", 64))...)...)
	if err != nil {
		t.Fatalf("dispatch run --dry-run: %v\n%s", err, dry)
	}
	var runEnvelope dispatchRunEnvelope
	if err := json.Unmarshal([]byte(dry), &runEnvelope); err != nil {
		t.Fatal(err)
	}
	if runEnvelope.Schema != dispatchRunSchema || !runEnvelope.DryRun {
		t.Fatalf("run envelope = %#v", runEnvelope)
	}
	if !reflect.DeepEqual(planEnvelope.Claims, runEnvelope.Claims) {
		t.Fatalf("plan and dry run disagree:\n%#v\n%#v", planEnvelope.Claims, runEnvelope.Claims)
	}
	if runEnvelope.Claimed != 0 || runEnvelope.Failed != 0 || runEnvelope.Planned != len(planEnvelope.Claims) {
		t.Fatalf("a dry run must publish nothing: %#v", runEnvelope)
	}
	for _, item := range runEnvelope.Dispatched {
		if item.Status != "planned" {
			t.Fatalf("dry-run item status = %q, want planned", item.Status)
		}
	}
}

// Same signed state, same instant, same bound, same plan. Determinism is what
// makes replay safe, so it is asserted over the real read path and not only
// over the pure planner.
func TestDispatchPlanCLIIsDeterministic(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	args := []string{"dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z"}
	first, err := runSwarmCLI(args...)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		next, err := runSwarmCLI(args...)
		if err != nil {
			t.Fatal(err)
		}
		if next != first {
			t.Fatalf("run %d differs byte for byte:\n%s\n%s", i, first, next)
		}
	}
}

// The caller-authority discipline, held at the source level rather than
// promised in prose.
//
// Dispatch must not name a principal, must not hold a key, and must not sign
// anything itself: it builds ordinary commands and hands them to the same
// runtime every other mutation uses. The `claimer` parameter is the specific
// trap -- `task/claim` accepts one, and sending it would turn dispatch from a
// worker claiming its own next task into an assignment engine, which is the
// automation-principal shape the plan rules out.
func TestDispatchCLINamesNoPrincipalAndSignsNothingItself(t *testing.T) {
	body, err := os.ReadFile("dispatch_cli.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(body)
	code := strings.Join(dispatchSourceLines(t, source), "\n")

	for _, forbidden := range []string{"\"claimer\"", "\"assignee\"", "PrivateKey", "nsec",
		"Sign(", "SignEvent", "GenerateKey", "NewSigner"} {
		if strings.Contains(code, forbidden) {
			t.Fatalf("dispatch_cli.go contains %q: dispatch travels under the caller's own key and names nobody",
				forbidden)
		}
	}
	// The one seam it may use is the shared signed-mutation runtime, which is
	// the same one every other caller-authored mutation goes through.
	if !strings.Contains(code, "runtime.ExecuteSignedMutation") {
		t.Fatal("dispatch no longer submits through the shared signed-mutation runtime")
	}
	// And the command it submits must be the ordinary claim, not a new one.
	if !strings.Contains(code, `"task-claim"`) {
		t.Fatal("dispatch no longer submits ordinary task/claim commands")
	}
	if strings.Contains(code, `"dispatch/`) {
		t.Fatal("dispatch_cli.go names a dispatch/* method; dispatch registers none")
	}
}

// dispatchSourceLines strips comments so the assertions above test the code
// rather than the prose explaining why the code does not do those things.
func dispatchSourceLines(t *testing.T, source string) []string {
	t.Helper()
	lines := strings.Split(source, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func seedSwarmIndexWithGrants(t *testing.T, workers []string) string {
	t.Helper()
	path := seedSwarmCLIIndex(t, false)
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, principal := range workers {
			grant := indexstore.RoleGrantRecord{
				Key:                  indexstore.RoleGrantKey{Repository: cliDependencyRepository, Team: teamCoordinate(cliDependencyRepository), Principal: principal},
				ProjectionGeneration: "generation",
				GrantID:              "grant-" + principal,
				State:                protocol.RoleGrantActive,
				Roles:                []protocol.GrantRole{protocol.GrantRoleWorker},
				RepositoryScopes:     []string{cliDependencyRepository},
				DelegationDepth:      1,
				IssuedAt:             200,
				IssuedByEventID:      "grant-event-" + principal,
				SecurityFrontier:     []string{"grant-event-" + principal},
				Policy:               "policy",
				PolicyEventID:        "policy-event",
				Completeness:         indexstore.CompletenessComplete,
			}
			canonical, cErr := indexstore.CanonicalRoleGrantRecord(grant)
			if cErr != nil {
				return cErr
			}
			if _, cErr := tx.ReplaceRoleGrantProjection(ctx, canonical, 0); cErr != nil {
				return cErr
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func teamCoordinate(repository string) string {
	parts := strings.SplitN(repository, ":", 3)
	if len(parts) != 3 {
		panic("invalid repository coordinate")
	}
	owner := parts[1]
	orgCoord, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "testorg")
	if err != nil {
		panic("cannot build org coordinate: " + err.Error())
	}
	teamCoord, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, orgCoord, "testteam")
	if err != nil {
		panic("cannot build team coordinate: " + err.Error())
	}
	return teamCoord
}

func TestDispatchPlanRosterRefusesNonGrantee(t *testing.T) {
	path := seedSwarmIndexWithGrants(t, []string{"grad"})
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	_, err := runSwarmCLI("dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z",
		"--to", "stranger")
	if commandErrorExitCode(err) != exitRejected {
		t.Fatalf("non-grantee in roster: exit = %d err = %v", commandErrorExitCode(err), err)
	}
}

func TestDispatchPlanRosterDeterministic(t *testing.T) {
	path := seedSwarmIndexWithGrants(t, []string{"alice", "bob"})
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	args := []string{"dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z",
		"--to", "alice", "--to", "bob"}
	first, err := runSwarmCLI(args...)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		next, err := runSwarmCLI(args...)
		if err != nil {
			t.Fatal(err)
		}
		if next != first {
			t.Fatalf("run %d differs byte for byte", i)
		}
	}
}

func TestDispatchPlanRosterCompanionMapping(t *testing.T) {
	path := seedSwarmIndexWithGrants(t, []string{"alice", "bob"})
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z",
		"--to", "alice", "--to", "bob")
	if err != nil {
		t.Fatal(err)
	}
	var envelope dispatchPlanEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Roster) != 2 || envelope.Roster[0] != "alice" || envelope.Roster[1] != "bob" {
		t.Fatalf("roster = %v, want [alice, bob]", envelope.Roster)
	}
	for _, claim := range envelope.Claims {
		if claim.Assignee == "" {
			t.Fatalf("task %q has no assignee in a roster plan", claim.TaskID)
		}
		if claim.Assignee != "alice" && claim.Assignee != "bob" {
			t.Fatalf("task %q assigned to %q, not in roster", claim.TaskID, claim.Assignee)
		}
	}
	// Self-claim plan has no assignee anywhere.
	path2 := seedSwarmCLIIndex(t, false)
	selfOutput, selfErr := runSwarmCLI("dispatch", "plan", "blocked", "--json", "--repo-addr", cliDependencyRepository,
		"--index-db", path2, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if selfErr != nil {
		t.Fatal(selfErr)
	}
	var selfEnv dispatchPlanEnvelope
	if err := json.Unmarshal([]byte(selfOutput), &selfEnv); err != nil {
		t.Fatal(err)
	}
	for _, claim := range selfEnv.Claims {
		if claim.Assignee != "" {
			t.Fatalf("self-claim plan must not name an assignee: %q -> %q", claim.TaskID, claim.Assignee)
		}
	}
}

func TestDispatchPlanTextCompanionMapping(t *testing.T) {
	path := seedSwarmIndexWithGrants(t, []string{"alice"})
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("dispatch", "plan", "blocked", "--repo-addr", cliDependencyRepository,
		"--index-db", path, "--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z",
		"--to", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "assign\tblocked-open\talice") {
		t.Fatalf("text output missing companion mapping:\n%s", output)
	}
}
