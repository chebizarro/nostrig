package formula

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type formulaEvidenceSource struct{ evidence MoleculeEvidence }

func (s formulaEvidenceSource) Load(context.Context, string, string) (MoleculeEvidence, error) {
	return s.evidence, nil
}

type formulaPolicyProvider struct{ policy dependency.Policy }

func (p formulaPolicyProvider) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return p.policy, nil
}

func TestMoleculeProgressAndReadyUseOneProofAndExcludeRoot(t *testing.T) {
	repository := "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:repo"
	policy := dependency.CompatibilityPolicyV1(repository)
	policy.Relations = append(policy.Relations, dependency.RelationRule{Relation: dependency.RelationUntil, AffectsReadiness: true, MissingTargetBehavior: dependency.MissingTargetBlocking, AllowedGateModes: []dependency.GateMode{dependency.GateHuman}})
	policy.Revision = ""
	policyJSON, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	canonicalPolicy, err := indexstore.CanonicalJSON(policyJSON)
	if err != nil {
		t.Fatal(err)
	}
	policy.Revision = indexstore.DigestBytes(canonicalPolicy)
	run := protocol.MoleculeRunV1{Repository: repository, RunID: "run-1", PlanDigest: "plan", Lifecycle: protocol.MoleculeLifecycleActive,
		Mode: protocol.MoleculeModePersistent, RootTaskID: "root", Steps: []protocol.MoleculeStepBindingV1{{StepKey: "build", TaskID: "child"}}}
	metadata := json.RawMessage(`{"gate_id":"review","response_required":true,"run_id":"run-1","state":"pending"}`)
	snapshot := dependency.GraphSnapshot{Repository: repository, GenerationID: "generation", SnapshotToken: "snapshot", PolicyRevision: policy.Revision, Completeness: indexstore.CompletenessComplete,
		Tasks: []dependency.GraphTask{
			{TaskID: "root", State: protocol.TaskStateV3{ID: "root", IssueType: "epic", Status: "open", StatusCategory: protocol.StatusStarted}, ProjectionRevision: "root-proof", FrontierDigest: "root-frontier", Completeness: indexstore.CompletenessComplete},
			{TaskID: "child", State: protocol.TaskStateV3{ID: "child", ParentID: "root", Status: "open", StatusCategory: protocol.StatusUnstarted}, ProjectionRevision: "child-proof", FrontierDigest: "child-frontier", Completeness: indexstore.CompletenessComplete},
		},
		Edges: []dependency.GraphEdge{{SourceTaskID: "child", Relation: dependency.RelationUntil, TargetKind: dependency.TargetExternalCapability,
			Dependency: protocol.TaskDependency{EdgeID: "gate-edge", Source: "child", Target: "external:molecule:gate", Type: string(dependency.RelationUntil), GateMode: string(dependency.GateHuman), Metadata: metadata}}},
		Gaps: []dependency.GraphGap{}}
	evidence := MoleculeEvidence{Run: indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: run.RunID}, Run: run, EventID: "run-event", RowRevision: 4}, Snapshot: snapshot,
		Gates: []indexstore.GateStateRecord{{Key: indexstore.GateKey{Repository: repository, SourceTaskID: "child", GateID: "review"}, ProjectionGeneration: "generation", RunID: run.RunID,
			Decision: protocol.GateDecisionApproved, WinnerEventID: "gate-event", ProofRevision: "gate-proof", Completeness: indexstore.CompletenessComplete}}}
	service := RunService{Repository: repository, Evidence: formulaEvidenceSource{evidence: evidence}, Policies: formulaPolicyProvider{policy: policy}}
	at := time.Unix(100, 0).UTC()
	progress, err := service.Progress(context.Background(), MoleculeProgressRequest{Repository: repository, RunID: run.RunID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	if progress.GenerationID != "generation" || progress.SnapshotToken != "snapshot" || progress.PolicyRevision == "" || progress.RunEventID != "run-event" || progress.RunRevision != 4 {
		t.Fatalf("progress proof coordinates=%#v", progress)
	}
	if progress.State != MoleculeStateActive || !progress.StructuralValid || progress.Counts.Ready != 1 || len(progress.Steps) != 1 || !progress.Steps[0].Ready {
		t.Fatalf("approved progress=%#v", progress)
	}
	ready, err := service.Ready(context.Background(), MoleculeProgressRequest{Repository: repository, RunID: run.RunID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	if ready.SnapshotToken != progress.SnapshotToken || len(ready.Ready) != 1 || ready.Ready[0].TaskID != "child" || len(ready.Excluded) != 0 {
		t.Fatalf("ready partition=%#v", ready)
	}

	evidence.Gates = nil
	service.Evidence = formulaEvidenceSource{evidence: evidence}
	blocked, err := service.Progress(context.Background(), MoleculeProgressRequest{Repository: repository, RunID: run.RunID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Counts.Ready != 0 || blocked.Counts.Gated != 1 || len(blocked.Steps[0].Exclusions) != 1 || blocked.Steps[0].Exclusions[0].Code != dependency.ReasonGateUnresolved {
		t.Fatalf("missing gate proof did not fail closed: %#v", blocked)
	}

	evidence.Gates = []indexstore.GateStateRecord{{Key: indexstore.GateKey{Repository: repository, SourceTaskID: "child", GateID: "review"}, ProjectionGeneration: "generation", RunID: run.RunID,
		Decision: protocol.GateDecisionApproved, WinnerEventID: "gate-event", ProofRevision: "gate-proof", Completeness: indexstore.CompletenessComplete}}
	evidence.Snapshot.Tasks[1].State.Status, evidence.Snapshot.Tasks[1].State.StatusCategory = "done", protocol.StatusCompleted
	service.Evidence = formulaEvidenceSource{evidence: evidence}
	complete, err := service.Progress(context.Background(), MoleculeProgressRequest{Repository: repository, RunID: run.RunID, At: at})
	if err != nil {
		t.Fatal(err)
	}
	if complete.State != MoleculeStateComplete || complete.Counts.Completed != 1 {
		t.Fatalf("child completion was not derived independently of root: %#v", complete)
	}
}
