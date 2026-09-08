package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type emptyMoleculeState struct{}

func (emptyMoleculeState) LoadMoleculeByInstance(context.Context, string, string) (*indexstore.MoleculeRunRecord, error) {
	return nil, nil
}

type acceptingHierarchyGroup struct{}

func (acceptingHierarchyGroup) PrepareHierarchyGroup(_ context.Context, request HierarchyGroupRequest) (HierarchyGroupResult, error) {
	if len(request.Members) != 3 || request.Members[0].IssueType != "epic" {
		return HierarchyGroupResult{}, errors.New("unexpected hierarchy group")
	}
	return HierarchyGroupResult{GenerationID: "generation"}, nil
}

type moleculeSnapshotSource struct{ snapshot dependency.GraphSnapshot }

func (s moleculeSnapshotSource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return s.snapshot, nil
}

type moleculePolicySource struct{ policy dependency.Policy }

func (s moleculePolicySource) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return s.policy, nil
}

func TestPrepareMoleculePourBuildsStableOrderedSignedGroup(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:" + secret.Public().Hex() + ":repo"
	policy := dependency.CompatibilityPolicyV1(repository)
	validator := &dependency.Validator{Source: moleculeSnapshotSource{snapshot: dependency.GraphSnapshot{Repository: repository, SnapshotToken: "snapshot", PolicyRevision: policy.Revision, Completeness: indexstore.CompletenessComplete}}, Policies: moleculePolicySource{policy: policy}}
	proto := formula.ProtoV1{
		Schema: formula.SchemaProtoV1, FormulaID: "release", FormulaRevision: strings.Repeat("a", 64), Category: protocol.FormulaCategoryWork,
		Provenance: []formula.RevisionProvenance{}, Variables: []protocol.FormulaVariableV1{}, Bindings: map[string]json.RawMessage{},
		Steps:        []protocol.FormulaStepV1{{Key: "build", Title: "Build"}, {Key: "ship", Title: "Ship"}},
		Dependencies: []protocol.FormulaDependencyV1{{Step: "ship", Requires: "build", Relation: "blocks"}},
	}
	proto.ProtoDigest, err = formula.ProtoDigest(proto)
	if err != nil {
		t.Fatal(err)
	}
	preparer := &MoleculeMutationPreparer{State: emptyMoleculeState{}, Hierarchy: acceptingHierarchyGroup{}, DependencyValidator: validator, Signer: signer,
		MaterializerConfig: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "molecule-test"}, Authorization: allowA1Mutation()}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	request := MoleculePourRequest{CommandID: strings.Repeat("1", 64), Repository: repository, Proto: proto, Bindings: map[string]json.RawMessage{}, InstanceKey: "release-1", Mode: protocol.MoleculeModePersistent,
		At: time.Unix(1_700_000_000, 0).UTC(), Policy: PolicyReference{Coordinate: "30910:" + secret.Public().Hex() + ":" + policyD, EventID: strings.Repeat("2", 64)}}
	group, err := preparer.PrepareMoleculePour(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if group.Kind != MutationGroupMoleculePour || group.Proof.ProofDigest == "" || len(group.Bundles) != 5 {
		t.Fatalf("group=%#v", group)
	}
	if group.Bundles[0].ResourceKind != ResourceKindMoleculeRun || group.Bundles[0].ResultMolecule.Lifecycle != protocol.MoleculeLifecyclePreparing || group.Bundles[1].ResultIssue.IssueType != "epic" || group.Bundles[4].ResultMolecule.Lifecycle != protocol.MoleculeLifecycleActive {
		t.Fatalf("bundle order=%#v", group.Bundles)
	}
	if group.Bundles[2].ResultIssue.Title != "Build" || group.Bundles[3].ResultIssue.Title != "Ship" {
		t.Fatalf("children are not step-key ordered: %s %s", group.Bundles[2].ResultIssue.Title, group.Bundles[3].ResultIssue.Title)
	}
	for _, bundle := range group.Bundles {
		if bundle.EntityEvent != nil && bundle.EntityEvent.ID == gonostr.ZeroID {
			t.Fatal("unsigned molecule entity")
		}
		for _, operation := range bundle.Operations {
			if operation.Event.ID == gonostr.ZeroID {
				t.Fatal("unsigned task operation")
			}
		}
	}
	retryRequest := request
	retryRequest.CommandID = strings.Repeat("3", 64)
	retry, err := preparer.PrepareMoleculePour(context.Background(), retryRequest)
	if err != nil || retry.GroupID != group.GroupID || retry.Bundles[0].EntityEvent.ID != group.Bundles[0].EntityEvent.ID {
		t.Fatalf("idempotent retry=%#v err=%v", retry, err)
	}
	concurrent := request
	concurrent.InstanceKey = "release-concurrent"
	groups := make([]*MutationGroup, 8)
	errs := make([]error, len(groups))
	var wait sync.WaitGroup
	for index := range groups {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			candidate := concurrent
			candidate.CommandID = strings.Repeat(string("456789ab"[index]), 64)
			groups[index], errs[index] = preparer.PrepareMoleculePour(context.Background(), candidate)
		}(index)
	}
	wait.Wait()
	for index := range groups {
		if errs[index] != nil || groups[index] == nil || groups[index].GroupID != groups[0].GroupID || groups[index].Bundles[0].EntityEvent.ID != groups[0].Bundles[0].EntityEvent.ID {
			t.Fatalf("concurrent pour %d group=%#v err=%v", index, groups[index], errs[index])
		}
	}

	changed := request
	changed.Proto = proto
	changed.Proto.Steps[0].Title = "Different"
	changed.Proto.ProtoDigest, _ = formula.ProtoDigest(changed.Proto)
	_, err = preparer.PrepareMoleculePour(context.Background(), changed)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "molecule_plan_conflict" {
		t.Fatalf("changed plan error=%v", err)
	}
}

// A swarm formula is *executed* by the same durable pour path a work formula
// travels: Instantiate accepts `work` and `swarm` on one case arm, and the only
// intended difference is the queue the resulting tasks land in.
//
// Nothing asserted that end to end. Before this test, `swarm` appeared only in
// cook tests and as the *negative* case in cmd/bd (a category disagreeing with
// its proto), so the plan's claim that "work and swarm pours now persist
// deterministic runs and real task groups" rested on no execution evidence at
// all -- which is what let the inventory keep calling swarm run execution
// outstanding long after the formula runtime delivered it (nostrig-xjlj).
func TestPrepareMoleculePourExecutesASwarmFormulaOnTheSameSignedPathAsWork(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:" + secret.Public().Hex() + ":repo"
	policy := dependency.CompatibilityPolicyV1(repository)
	validator := &dependency.Validator{Source: moleculeSnapshotSource{snapshot: dependency.GraphSnapshot{Repository: repository, SnapshotToken: "snapshot", PolicyRevision: policy.Revision, Completeness: indexstore.CompletenessComplete}}, Policies: moleculePolicySource{policy: policy}}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}

	pour := func(t *testing.T, category protocol.FormulaCategory, instanceKey string) *MutationGroup {
		t.Helper()
		proto := formula.ProtoV1{
			Schema: formula.SchemaProtoV1, FormulaID: "release", FormulaRevision: strings.Repeat("a", 64), Category: category,
			Provenance: []formula.RevisionProvenance{}, Variables: []protocol.FormulaVariableV1{}, Bindings: map[string]json.RawMessage{},
			Steps:        []protocol.FormulaStepV1{{Key: "build", Title: "Build"}, {Key: "ship", Title: "Ship"}},
			Dependencies: []protocol.FormulaDependencyV1{{Step: "ship", Requires: "build", Relation: "blocks"}},
		}
		digest, digestErr := formula.ProtoDigest(proto)
		if digestErr != nil {
			t.Fatal(digestErr)
		}
		proto.ProtoDigest = digest
		preparer := &MoleculeMutationPreparer{State: emptyMoleculeState{}, Hierarchy: acceptingHierarchyGroup{}, DependencyValidator: validator, Signer: signer,
			MaterializerConfig: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "molecule-test"}, Authorization: allowA1Mutation()}
		group, pourErr := preparer.PrepareMoleculePour(context.Background(), MoleculePourRequest{
			CommandID: strings.Repeat("1", 64), Repository: repository, Proto: proto, Bindings: map[string]json.RawMessage{},
			InstanceKey: instanceKey, Mode: protocol.MoleculeModePersistent, At: time.Unix(1_700_000_000, 0).UTC(),
			Policy: PolicyReference{Coordinate: "30910:" + secret.Public().Hex() + ":" + policyD, EventID: strings.Repeat("2", 64)},
		})
		if pourErr != nil {
			t.Fatalf("%s pour: %v", category, pourErr)
		}
		return group
	}

	// A swarm pour is a real durable run rather than advice: the same five-bundle
	// preparing -> root epic -> step-ordered children -> active group, every
	// event signed, every task in the swarm queue.
	swarm := pour(t, protocol.FormulaCategorySwarm, "swarm-1")
	if swarm.Kind != MutationGroupMoleculePour || swarm.Proof.ProofDigest == "" || len(swarm.Bundles) != 5 {
		t.Fatalf("swarm group=%#v", swarm)
	}
	if swarm.Bundles[0].ResultMolecule.Lifecycle != protocol.MoleculeLifecyclePreparing || swarm.Bundles[4].ResultMolecule.Lifecycle != protocol.MoleculeLifecycleActive {
		t.Fatalf("swarm lifecycle bundles=%#v", swarm.Bundles)
	}
	if swarm.Bundles[0].ResultMolecule.Category != protocol.FormulaCategorySwarm {
		t.Fatalf("the run does not record its category: %#v", swarm.Bundles[0].ResultMolecule)
	}
	if swarm.Bundles[1].ResultIssue == nil || swarm.Bundles[1].ResultIssue.IssueType != "epic" {
		t.Fatalf("swarm root is not an epic: %#v", swarm.Bundles[1].ResultIssue)
	}
	if swarm.Bundles[2].ResultIssue.Title != "Build" || swarm.Bundles[3].ResultIssue.Title != "Ship" {
		t.Fatalf("swarm children are not step-key ordered: %s %s", swarm.Bundles[2].ResultIssue.Title, swarm.Bundles[3].ResultIssue.Title)
	}
	for _, bundle := range swarm.Bundles {
		if bundle.EntityEvent != nil && bundle.EntityEvent.ID == gonostr.ZeroID {
			t.Fatal("unsigned swarm molecule entity")
		}
		for _, operation := range bundle.Operations {
			if operation.Event.ID == gonostr.ZeroID {
				t.Fatal("unsigned swarm task operation")
			}
		}
		if bundle.ResultIssue != nil && bundle.ResultIssue.Queue != string(protocol.FormulaCategorySwarm) {
			t.Fatalf("swarm task landed in queue %q", bundle.ResultIssue.Queue)
		}
	}

	// Same path, different queue: that is the whole of the difference between
	// the two executable categories, and saying so here is what would catch a
	// future change that quietly gave swarm its own semantics.
	work := pour(t, protocol.FormulaCategoryWork, "work-1")
	if len(work.Bundles) != len(swarm.Bundles) {
		t.Fatalf("work and swarm produced different shapes: %d vs %d", len(work.Bundles), len(swarm.Bundles))
	}
	for index, bundle := range work.Bundles {
		if bundle.ResultIssue == nil || swarm.Bundles[index].ResultIssue == nil {
			continue
		}
		if bundle.ResultIssue.Queue != string(protocol.FormulaCategoryWork) {
			t.Fatalf("work task landed in queue %q", bundle.ResultIssue.Queue)
		}
		if bundle.ResultIssue.Title != swarm.Bundles[index].ResultIssue.Title || bundle.ResultIssue.IssueType != swarm.Bundles[index].ResultIssue.IssueType {
			t.Fatalf("bundle %d differs beyond the queue", index)
		}
	}

	// The category is identity-bearing rather than cosmetic. The run ID derives
	// from repository and instance key only, so a swarm pour and a work pour of
	// the same formula under one instance key are the *same run* -- but the
	// category is bound into the plan digest, so the second is refused rather
	// than silently re-labelling the first's queue.
	sameKeySwarm := pour(t, protocol.FormulaCategorySwarm, "shared")
	proto := formula.ProtoV1{
		Schema: formula.SchemaProtoV1, FormulaID: "release", FormulaRevision: strings.Repeat("a", 64), Category: protocol.FormulaCategoryWork,
		Provenance: []formula.RevisionProvenance{}, Variables: []protocol.FormulaVariableV1{}, Bindings: map[string]json.RawMessage{},
		Steps:        []protocol.FormulaStepV1{{Key: "build", Title: "Build"}, {Key: "ship", Title: "Ship"}},
		Dependencies: []protocol.FormulaDependencyV1{{Step: "ship", Requires: "build", Relation: "blocks"}},
	}
	if proto.ProtoDigest, err = formula.ProtoDigest(proto); err != nil {
		t.Fatal(err)
	}
	preparer := &MoleculeMutationPreparer{State: emptyMoleculeState{}, Hierarchy: acceptingHierarchyGroup{}, DependencyValidator: validator, Signer: signer,
		MaterializerConfig: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "molecule-test"}, Authorization: allowA1Mutation()}
	_, err = preparer.PrepareMoleculePour(context.Background(), MoleculePourRequest{
		CommandID: strings.Repeat("1", 64), Repository: repository, Proto: proto, Bindings: map[string]json.RawMessage{},
		InstanceKey: "shared", Mode: protocol.MoleculeModePersistent, At: time.Unix(1_700_000_000, 0).UTC(),
		Policy: PolicyReference{Coordinate: "30910:" + secret.Public().Hex() + ":" + policyD, EventID: strings.Repeat("2", 64)},
	})
	var categoryConflict *ConflictError
	if !errors.As(err, &categoryConflict) || categoryConflict.Reason != "molecule_plan_conflict" {
		t.Fatalf("re-pouring one instance key under a different category was not refused: %v", err)
	}
	if categoryConflict.ExpectedEventID != sameKeySwarm.PlanDigest {
		t.Fatalf("the conflict does not name the swarm plan it is protecting: %#v", categoryConflict)
	}
}
