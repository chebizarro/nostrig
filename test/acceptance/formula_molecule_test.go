package acceptance

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type acceptanceMoleculeEvidence struct{ value formula.MoleculeEvidence }

func (s acceptanceMoleculeEvidence) Load(context.Context, string, string) (formula.MoleculeEvidence, error) {
	return s.value, nil
}

type acceptanceMoleculePolicy struct{ value dependency.Policy }

func (p acceptanceMoleculePolicy) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return p.value, nil
}

func TestFormulaMoleculePourGateProgressAndWispExpiry(t *testing.T) {
	repository := "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:acceptance"
	source, err := formula.DecodeSource([]byte(`{"schema":"manifest.formula.v1","formula_id":"release","name":"Release","category":"work","steps":[{"key":"build","title":"Build"},{"key":"deploy","title":"Deploy"}],"dependencies":[{"step":"deploy","requires":"build","relation":"blocks","gate":{"key":"review","mode":"human"}}]}`), formula.FormatJSON, "release.json")
	if err != nil {
		t.Fatal(err)
	}
	proto, err := formula.Cook(context.Background(), source, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	plan, err := formula.Instantiate(formula.PourRequest{Repository: repository, Proto: proto, InstanceKey: "release-1", Mode: protocol.MoleculeModeWisp, TTLSeconds: formula.MinWispTTLSeconds, AtUnix: at.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if plan.ActiveRun.ExpiresAt == nil || plan.Root.ExpiresAt == nil || len(plan.Children) != 2 || plan.Children[0].ExpiresAt == nil || plan.Children[1].ExpiresAt == nil {
		t.Fatalf("pour did not bind one TTL: %#v", plan)
	}
	byStep := map[string]string{}
	for _, step := range plan.ActiveRun.Steps {
		byStep[step.StepKey] = step.TaskID
	}
	policy := dependency.CompatibilityPolicyV1(repository)
	for index := range policy.Relations {
		if policy.Relations[index].Relation == dependency.RelationBlocks {
			policy.Relations[index].AllowedGateModes = []dependency.GateMode{dependency.GateHuman, dependency.GateNone}
		}
	}
	policy.Revision = ""
	policyJSON, _ := json.Marshal(policy)
	canonicalPolicy, _ := indexstore.CanonicalJSON(policyJSON)
	policy.Revision = indexstore.DigestBytes(canonicalPolicy)
	gate := plan.ActiveRun.Edges[0]
	metadata := json.RawMessage(`{"gate_id":"` + gate.GateID + `","response_required":true,"run_id":"` + plan.RunID + `","state":"pending"}`)
	snapshot := dependency.GraphSnapshot{Repository: repository, GenerationID: "generation", SnapshotToken: "snapshot", PolicyRevision: policy.Revision, Completeness: indexstore.CompletenessComplete,
		Tasks: []dependency.GraphTask{
			{TaskID: plan.Root.TaskID, State: protocol.TaskStateV3{ID: plan.Root.TaskID, IssueType: "epic", Status: "open", StatusCategory: protocol.StatusStarted}, ProjectionRevision: "root-proof", FrontierDigest: "root-frontier", Completeness: indexstore.CompletenessComplete},
			{TaskID: byStep["build"], State: protocol.TaskStateV3{ID: byStep["build"], ParentID: plan.Root.TaskID, Status: "done", StatusCategory: protocol.StatusCompleted}, ProjectionRevision: "build-proof", FrontierDigest: "build-frontier", Completeness: indexstore.CompletenessComplete},
			{TaskID: byStep["deploy"], State: protocol.TaskStateV3{ID: byStep["deploy"], ParentID: plan.Root.TaskID, Status: "open", StatusCategory: protocol.StatusUnstarted}, ProjectionRevision: "deploy-proof", FrontierDigest: "deploy-frontier", Completeness: indexstore.CompletenessComplete},
		},
		Edges: []dependency.GraphEdge{{SourceTaskID: gate.SourceTaskID, Relation: dependency.RelationBlocks, TargetKind: dependency.TargetLocalTask,
			Dependency: protocol.TaskDependency{EdgeID: gate.EdgeID, Source: gate.SourceTaskID, Target: gate.TargetTaskID, Type: string(dependency.RelationBlocks), GateMode: string(dependency.GateHuman), Metadata: metadata}}}, Gaps: []dependency.GraphGap{}}
	evidence := formula.MoleculeEvidence{Run: indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: plan.RunID}, Run: plan.ActiveRun, EventID: "run-event", RowRevision: 2}, Snapshot: snapshot,
		Gates: []indexstore.GateStateRecord{{Key: indexstore.GateKey{Repository: repository, SourceTaskID: gate.SourceTaskID, GateID: gate.GateID}, ProjectionGeneration: "generation", RunID: plan.RunID,
			Decision: protocol.GateDecisionApproved, WinnerEventID: "gate-event", ProofRevision: "gate-proof", Completeness: indexstore.CompletenessComplete}}}
	service := formula.RunService{Repository: repository, Evidence: acceptanceMoleculeEvidence{value: evidence}, Policies: acceptanceMoleculePolicy{value: policy}}
	progress, err := service.Progress(context.Background(), formula.MoleculeProgressRequest{Repository: repository, RunID: plan.RunID, At: at.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := service.Ready(context.Background(), formula.MoleculeProgressRequest{Repository: repository, RunID: plan.RunID, At: at.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if progress.State != formula.MoleculeStateActive || progress.Counts.Completed != 1 || len(ready.Ready) != 1 || ready.Ready[0].TaskID != byStep["deploy"] {
		t.Fatalf("proof-derived run result progress=%#v ready=%#v", progress, ready)
	}
	expired, err := service.Progress(context.Background(), formula.MoleculeProgressRequest{Repository: repository, RunID: plan.RunID, At: time.Unix(*plan.ActiveRun.ExpiresAt, 0).UTC()})
	if err != nil || expired.State != formula.MoleculeStateExpired {
		t.Fatalf("wisp expiry state=%s err=%v", expired.State, err)
	}
}
