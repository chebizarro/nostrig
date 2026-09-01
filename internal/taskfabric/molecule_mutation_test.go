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
