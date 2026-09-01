package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

func TestMoleculeRunTypedEntityAndIdentity(t *testing.T) {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/test"
	expires := int64(200)
	run := MoleculeRunV1{Schema: SchemaMoleculeRunV1, Repository: repository, RunID: "run", InstanceKey: "instance", FormulaID: "formula", FormulaRevision: strings.Repeat("1", 64), ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat("3", 64), Category: FormulaCategoryWork, Mode: MoleculeModeWisp, Lifecycle: MoleculeLifecyclePreparing, LifecycleRevision: 1, CreatedAt: 100, ExpiresAt: &expires, RootTaskID: "task", Steps: []MoleculeStepBindingV1{{StepKey: "root", TaskID: "task", Queue: "default", TemplateID: "template"}}, Edges: []MoleculeEdgeBindingV1{}}
	entity, err := BuildMoleculeRunEntity(run)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != EntityMoleculeRun || entity.Scope != repository || entity.ID != "run" {
		t.Fatalf("entity=%#v", entity)
	}
	entity.ID = "other"
	if _, err := DecodeMoleculeRun(entity); err == nil {
		t.Fatal("identity mismatch accepted")
	}
}

func TestGateRespondShapeAndTypedValue(t *testing.T) {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/test"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := fmt.Sprintf("30910:%s:%s", strings.Repeat("a", 64), policyD)
	value, _ := json.Marshal(GateResponseV1{Schema: SchemaGateResponseV1, RunID: "run", GateID: "approval", Decision: GateDecisionApproved, ExpectedProofRevision: ""})
	body := Operation{Schema: SchemaOperationV1, Domain: DomainGate, Op: OpGateRespond, Repository: repository, TaskID: "task", Policy: policy, PolicyEventID: strings.Repeat("b", 64), Value: value}
	content, _ := json.Marshal(body)
	event := &gonostr.Event{Kind: KindOperation, CreatedAt: gonostr.Timestamp(time.Now().Unix()), Tags: gonostr.Tags{{TagSchema, SchemaOperationV1}, {TagTopic, DomainGate.Topic()}, {TagOp, string(OpGateRespond)}, {TagAddress, repository}, {TagAddress, policy}}, Content: string(content)}
	if _, err := ValidateOperationEvent(event); err != nil {
		t.Fatal(err)
	}
	body.Field = "status"
	content, _ = json.Marshal(body)
	event.Content = string(content)
	if _, err := ValidateOperationEvent(event); err == nil {
		t.Fatal("gate task field selector accepted")
	}
}
