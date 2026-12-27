package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// The shared formula testdata is the fixture these tests cook and pour.
//
// It was deliberately avoided when this file was written: its `$${literal}`
// escape was resolved into the cooked artifact, and the pour then read the
// result as a reference to a variable no formula declares, so the shared
// fixture cooked to a proto no surface could pour (nostrig-e3l). It is used
// here now because that is fixed, and using it is what proves the fix reaches
// the compatibility surface.

// A pour is only real if the coordinator accepts the request bd renders.
//
// Every corpus mutation step is a dry run: it builds and signs the request and
// never has it authorized. That is how `bd mol pour` came to send the proto's
// *name* as `proto`, its bindings as `variables`, and no category, mode, or
// evaluation time at all -- every pour refused with `category must match the
// proto category`, with nothing in the corpus able to see it (nostrig-03q).
//
// This runs the real commands: bd cooks a formula, bd renders a pour of the
// cooked artifact, and the request that comes out is handed to the
// coordinator's own decoding and preparation. The molecule machinery around it
// is stubbed exactly as the unit tests stub it; what is not stubbed is what was
// broken -- the parameter decoding, reached through the exported PrepareIntent,
// and the plan built from the decoded proto.
//
// The binding is load-bearing evidence, not decoration: the formula's `name` is
// required and unbound in the artifact, so a pour whose bindings did not arrive
// under the name the method reads is refused as `variable_missing`.
func TestBDPoursACookedFormulaTheCoordinatorAccepts(t *testing.T) {
	formulaRoot, formulaSource := formulaFixture(t)
	protoPath := filepath.Join(formulaRoot, "proto.json")

	chdir(t, bdWorkspaceDir(t))
	index := seedIndex(t, true)
	cooked := index.run(t, "--json", "cook", formulaSource,
		"--formula-root", formulaRoot, "--out", protoPath)
	if cooked.exit != bdcompat.ExitSuccess {
		t.Fatalf("cook exit = %d (stderr %q)", cooked.exit, cooked.stderr)
	}

	policy := repositoryPolicyCoordinate(t, index)
	const policyEventID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	poured := index.run(t, "--json", "--dry-run", "--recipient",
		"b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac",
		"mol", "pour", protoPath, "--instance-key", "acceptance-1",
		"--var", `name="release"`, "--policy", policy, "--policy-event-id", policyEventID)
	if poured.exit != bdcompat.ExitSuccess {
		t.Fatalf("mol pour exit = %d (stderr %q)", poured.exit, poured.stderr)
	}

	command, params := renderedRequest(t, poured.stdout)
	repository, _ := params["repo_addr"].(string)
	if repository == "" {
		t.Fatalf("the pour named no repository: %v", params)
	}

	prepared, err := preparePour(t, command, repository,
		taskfabric.PolicyReference{Coordinate: policy, EventID: policyEventID})
	if err != nil {
		t.Fatalf("the coordinator refused the request bd renders: %v", err)
	}
	// The formula plans a root, its two steps, and the run itself. Asserting
	// the plan is non-trivial is what distinguishes a decoded proto from an
	// empty one that merely was not refused.
	if len(prepared.Group.Bundles) < 4 {
		t.Fatalf("the prepared group has %d bundles, too few to have poured the decoded proto", len(prepared.Group.Bundles))
	}
}

// The corpus pour steps assert more than that bd renders something: the request
// one of them captured is handed to the coordinator here, so a golden that
// drifts into being unacceptable fails rather than being refreshed.
//
// This became possible with nostrig-e3l. While the shared fixture cooked to an
// unpourable proto, the corpus could only ever capture a request whose artifact
// no coordinator would plan.
func TestTheCorpusPourRequestIsOneTheCoordinatorAccepts(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join(corpusRoot(), "golden", "formula-molecule", "mol-pour-bindings.stdout"))
	if err != nil {
		t.Fatal(err)
	}
	command, params := renderedRequest(t, string(golden))
	repository, _ := params["repo_addr"].(string)
	coordinate, _ := params["policy"].(string)
	eventID, _ := params["policy_event_id"].(string)
	prepared, err := preparePour(t, command, repository,
		taskfabric.PolicyReference{Coordinate: coordinate, EventID: eventID})
	if err != nil {
		t.Fatalf("the coordinator refused the request the corpus captured: %v", err)
	}
	if len(prepared.Group.Bundles) < 4 {
		t.Fatalf("the prepared group has %d bundles, too few to have poured the decoded proto", len(prepared.Group.Bundles))
	}
}

// The contrast that makes the binding evidence rather than decoration: the same
// pour without --var is refused by the coordinator for the variable it never
// bound. If bindings travelled under a name the method does not read, every
// pour would fail this way -- which is what `variables` did.
func TestAPourThatBindsNothingIsRefusedForTheRequiredVariable(t *testing.T) {
	formulaRoot, formulaSource := formulaFixture(t)
	protoPath := filepath.Join(formulaRoot, "proto.json")
	chdir(t, bdWorkspaceDir(t))
	index := seedIndex(t, true)
	if cooked := index.run(t, "--json", "cook", formulaSource,
		"--formula-root", formulaRoot, "--out", protoPath); cooked.exit != bdcompat.ExitSuccess {
		t.Fatalf("cook exit = %d (stderr %q)", cooked.exit, cooked.stderr)
	}
	policy := repositoryPolicyCoordinate(t, index)
	const policyEventID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	poured := index.run(t, "--json", "--dry-run", "--recipient",
		"b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac",
		"mol", "pour", protoPath, "--instance-key", "acceptance-3",
		"--policy", policy, "--policy-event-id", policyEventID)
	if poured.exit != bdcompat.ExitSuccess {
		t.Fatalf("mol pour exit = %d (stderr %q)", poured.exit, poured.stderr)
	}
	command, params := renderedRequest(t, poured.stdout)
	if bindings, ok := params["bindings"].(map[string]any); !ok || len(bindings) != 0 {
		t.Fatalf("bindings = %v, want an empty object rather than an absent parameter", params["bindings"])
	}
	repository, _ := params["repo_addr"].(string)
	if _, err := preparePour(t, command, repository,
		taskfabric.PolicyReference{Coordinate: policy, EventID: policyEventID}); err == nil {
		t.Fatal("a pour that bound no required variable was accepted")
	} else if !strings.Contains(err.Error(), "variable") {
		t.Fatalf("refusal = %v, want the unbound required variable", err)
	}
}

// The category is not a label the caller chooses: molecule/pour requires it to
// agree with the proto it decodes, which is why bd derives it from the artifact
// rather than asking for it.
func TestAPourWhoseCategoryDisagreesWithItsProtoIsRefused(t *testing.T) {
	formulaRoot, formulaSource := formulaFixture(t)
	protoPath := filepath.Join(formulaRoot, "proto.json")
	chdir(t, bdWorkspaceDir(t))
	index := seedIndex(t, true)
	if cooked := index.run(t, "--json", "cook", formulaSource,
		"--formula-root", formulaRoot, "--out", protoPath); cooked.exit != bdcompat.ExitSuccess {
		t.Fatalf("cook exit = %d (stderr %q)", cooked.exit, cooked.stderr)
	}
	policy := repositoryPolicyCoordinate(t, index)
	const policyEventID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	poured := index.run(t, "--json", "--dry-run", "--recipient",
		"b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac",
		"mol", "pour", protoPath, "--instance-key", "acceptance-2",
		"--var", `name="release"`, "--policy", policy, "--policy-event-id", policyEventID)
	if poured.exit != bdcompat.ExitSuccess {
		t.Fatalf("mol pour exit = %d (stderr %q)", poured.exit, poured.stderr)
	}
	command, params := renderedRequest(t, poured.stdout)
	repository, _ := params["repo_addr"].(string)

	// Rewrite only the category, leaving every other parameter as bd rendered
	// it, and the request stops being acceptable.
	params["category"] = "swarm"
	command.Content = rewriteRequestParams(t, command.Content, params)

	if _, err := preparePour(t, command, repository,
		taskfabric.PolicyReference{Coordinate: policy, EventID: policyEventID}); err == nil {
		t.Fatal("a category that disagrees with the proto was accepted")
	} else if !strings.Contains(err.Error(), "category") {
		t.Fatalf("refusal = %v, want the category disagreement", err)
	}
}

// repositoryPolicyCoordinate is the pinned policy the fixture repository's
// operations are signed against. A pour carries policy evidence, and the
// protocol requires the canonical `policy:<repository>:current` coordinate
// rather than any well-formed one.
func repositoryPolicyCoordinate(t *testing.T, index seededIndex) string {
	t.Helper()
	repository := strings.TrimSpace(index.env["MANIFEST_REPO_ADDR"])
	coordinate, err := nip34.ParseRepositoryAddress(repository)
	if err != nil {
		t.Fatalf("fixture repository %q: %v", repository, err)
	}
	value, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, coordinate.Owner, value)
}

// preparePour runs one rendered request through the coordinator.
func preparePour(t *testing.T, command *gonostr.Event, repository string, policy taskfabric.PolicyReference) (*taskfabric.PreparedIntent, error) {
	t.Helper()
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	caller := gonostr.Generate().Public()
	command.PubKey = caller
	command.ID = command.GetID()

	dependencyPolicy := dependency.CompatibilityPolicyV1(repository)
	handler := &taskfabric.Handler{
		// The ledger is never reached on this path -- a pour is prepared by the
		// molecule preparer -- but PrepareIntent requires one for every
		// mutation.
		Ledger: &taskfabric.RelayLedger{},
		ACL: map[string]taskfabric.CallerPolicy{
			caller.Hex(): {Roles: []taskfabric.Role{taskfabric.RoleAdmin}, Repositories: []string{"*"}},
		},
		Audit: discardPourAudit{},
		DualWrite: &taskfabric.DualWriteConfig{
			Mode: taskfabric.ModeDualWrite, PolicyReferences: map[string]taskfabric.PolicyReference{repository: policy},
		},
		MoleculeMutations: &taskfabric.MoleculeMutationPreparer{
			State: absentMoleculeRun{}, Hierarchy: acceptingPourHierarchy{},
			DependencyValidator: &dependency.Validator{
				Source: pourSnapshot{snapshot: dependency.GraphSnapshot{
					Repository: repository, SnapshotToken: "snapshot",
					PolicyRevision: dependencyPolicy.Revision, Completeness: indexstore.CompletenessComplete,
				}},
				Policies: pourPolicy{policy: dependencyPolicy},
			},
			Signer:             signer,
			MaterializerConfig: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "compat-test"},
			Authorization: materializer.AuthorizationDecision{
				Outcome:      materializer.AuthorizationAllow,
				Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
			},
		},
	}
	prepared, err := handler.PrepareIntent(context.Background(), command, time.Unix(1767225600, 0).UTC())
	if err != nil {
		return nil, err
	}
	if prepared == nil || prepared.Group == nil || len(prepared.Group.Bundles) == 0 {
		t.Fatalf("no molecule group was prepared: %#v", prepared)
	}
	return prepared, nil
}

// renderedRequest rebuilds the signed intent one --json --dry-run result
// carries, which is the request bd would have published.
func renderedRequest(t *testing.T, stdout string) (*gonostr.Event, map[string]any) {
	t.Helper()
	var envelope struct {
		Data struct {
			Request struct {
				Kind      int        `json:"kind"`
				CreatedAt int64      `json:"created_at"`
				Tags      [][]string `json:"tags"`
				Content   string     `json:"content"`
			} `json:"request"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &envelope); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	request := envelope.Data.Request
	if strings.TrimSpace(request.Content) == "" {
		t.Fatal("the result carried no signed request")
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(request.Kind), CreatedAt: gonostr.Timestamp(request.CreatedAt),
		Content: request.Content,
	}
	for _, tag := range request.Tags {
		event.Tags = append(event.Tags, gonostr.Tag(tag))
	}
	var body struct {
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(request.Content), &body); err != nil {
		t.Fatal(err)
	}
	return event, body.Params
}

// rewriteRequestParams replaces the parameters of a rendered request, so a
// single one can be perturbed without rebuilding the envelope around it.
func rewriteRequestParams(t *testing.T, content string, params map[string]any) string {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	body["params"] = encoded
	rewritten, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(rewritten)
}

type discardPourAudit struct{}

func (discardPourAudit) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }

// absentMoleculeRun is a repository holding no prior run, so the pour is the
// first for its instance key.
type absentMoleculeRun struct{}

func (absentMoleculeRun) LoadMoleculeByInstance(context.Context, string, string) (*indexstore.MoleculeRunRecord, error) {
	return nil, nil
}

// acceptingPourHierarchy stands in for the display-identity coordinator: these
// tests are about a request reaching a plan, not about alias allocation.
type acceptingPourHierarchy struct{}

func (acceptingPourHierarchy) PrepareHierarchyGroup(_ context.Context, request taskfabric.HierarchyGroupRequest) (taskfabric.HierarchyGroupResult, error) {
	if len(request.Members) == 0 {
		return taskfabric.HierarchyGroupResult{}, errors.New("a pour must plan at least one task")
	}
	return taskfabric.HierarchyGroupResult{GenerationID: "generation"}, nil
}

type pourSnapshot struct{ snapshot dependency.GraphSnapshot }

func (s pourSnapshot) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return s.snapshot, nil
}

type pourPolicy struct{ policy dependency.Policy }

func (s pourPolicy) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return s.policy, nil
}
