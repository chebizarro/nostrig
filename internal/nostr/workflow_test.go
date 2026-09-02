package nostr

import (
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func workflowFixture(t *testing.T) (repository, policy, policyEvent string) {
	t.Helper()
	repository = "30617:" + strings.Repeat("a", 64) + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + strings.Repeat("a", 64) + ":" + policyD, strings.Repeat("c", 64)
}

func workflowConfiguration(t *testing.T, repository, policy, policyEvent, team string) protocol.WorkflowConfigurationV1 {
	t.Helper()
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: repository, Team: team,
		Policy: policy, PolicyEventID: policyEvent, InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
		},
	}
}

func TestBuildWorkflowConfigurationEntityEventValidates(t *testing.T) {
	repository, policy, policyEvent := workflowFixture(t)
	event, err := BuildWorkflowConfigurationEntityEvent(workflowConfiguration(t, repository, policy, policyEvent, ""), time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntityWorkflowConfiguration || entity.ID != protocol.WorkflowConfigurationEntityID || entity.Scope != repository {
		t.Fatalf("entity=%+v", entity)
	}
	decoded, err := protocol.DecodeWorkflowConfiguration(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.InitialStateID != "backlog" {
		t.Fatalf("decoded=%+v", decoded)
	}
}

func TestBuildManifestOperationEventCarriesWorkflowPin(t *testing.T) {
	repository, policy, policyEvent := workflowFixture(t)
	coordinate, err := protocol.WorkflowConfigurationCoordinate(strings.Repeat("a", 64), repository)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpFieldSet,
		Repository: repository, TaskID: "task-1", Policy: policy, PolicyEventID: policyEvent,
		Field: "status", Value: []byte(`"started"`),
		Workflow: coordinate, WorkflowEventID: strings.Repeat("d", 64),
	}
	event, err := BuildManifestOperationEvent(operation, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	addresses := 0
	for _, tag := range event.Tags {
		if len(tag) >= 2 && tag[0] == protocol.TagAddress && tag[1] == coordinate {
			addresses++
		}
	}
	if addresses != 1 {
		t.Fatalf("workflow coordinate must appear once in the a tag set, got %d", addresses)
	}
	if _, err := protocol.ValidateOperationEvent(event); err != nil {
		t.Fatal(err)
	}

	// Operations written before this contract revision carry no pin and stay valid.
	operation.Workflow, operation.WorkflowEventID = "", ""
	legacy, err := BuildManifestOperationEvent(operation, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.ValidateOperationEvent(legacy); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowPinRefusals(t *testing.T) {
	repository, policy, policyEvent := workflowFixture(t)
	coordinate, err := protocol.WorkflowConfigurationCoordinate(strings.Repeat("a", 64), repository)
	if err != nil {
		t.Fatal(err)
	}
	base := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpFieldSet,
		Repository: repository, TaskID: "task-1", Policy: policy, PolicyEventID: policyEvent,
		Field: "status", Value: []byte(`"started"`),
	}
	foreign, err := protocol.WorkflowConfigurationCoordinate(strings.Repeat("a", 64), "30617:"+strings.Repeat("b", 64)+":other")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*protocol.Operation){
		"coordinate without revision": func(o *protocol.Operation) { o.Workflow = coordinate },
		"revision without coordinate": func(o *protocol.Operation) { o.WorkflowEventID = strings.Repeat("d", 64) },
		"foreign repository": func(o *protocol.Operation) {
			o.Workflow, o.WorkflowEventID = foreign, strings.Repeat("d", 64)
		},
		"non-workflow coordinate": func(o *protocol.Operation) {
			o.Workflow, o.WorkflowEventID = policy, strings.Repeat("d", 64)
		},
		"uppercase revision": func(o *protocol.Operation) {
			o.Workflow, o.WorkflowEventID = coordinate, strings.Repeat("D", 64)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			operation := base
			mutate(&operation)
			if _, err := BuildManifestOperationEvent(operation, time.Unix(1_700_000_000, 0)); err == nil {
				t.Fatalf("%s must be refused", name)
			}
		})
	}

	t.Run("non-task domain", func(t *testing.T) {
		operation := protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
			Repository: repository, TaskID: "task-1", Policy: policy, PolicyEventID: policyEvent,
			Workflow: coordinate, WorkflowEventID: strings.Repeat("d", 64),
		}
		if _, err := BuildManifestOperationEvent(operation, time.Unix(1_700_000_000, 0)); err == nil {
			t.Fatal("only task-domain operations may pin a workflow configuration")
		}
	})
}
