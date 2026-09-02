package protocol

import (
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

const (
	workflowTestOwner  = "1111111111111111111111111111111111111111111111111111111111111111"
	workflowTestSigner = "2222222222222222222222222222222222222222222222222222222222222222"
	workflowTestEvent  = "3333333333333333333333333333333333333333333333333333333333333333"
)

func workflowTestRepository() string { return "30617:" + workflowTestOwner + ":manifest" }

// workflowTestAuthority is a real curve point, because repository policy
// validates its coordination authorities as public keys.
func workflowTestAuthority() string {
	var secret gonostr.SecretKey
	secret[31] = 21
	return secret.Public().Hex()
}

func workflowTestPolicy(t *testing.T) string {
	t.Helper()
	d, err := EntityDValue(EntityPolicy, workflowTestRepository(), "current")
	if err != nil {
		t.Fatal(err)
	}
	return "30910:" + workflowTestOwner + ":" + d
}

func workflowTestTeam(t *testing.T) string {
	t.Helper()
	organization, err := EntityCoordinate(EntityOrganization, workflowTestOwner, workflowTestRepository(), "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := EntityCoordinate(EntityTeam, workflowTestOwner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func workflowTestConfiguration(t *testing.T) WorkflowConfigurationV1 {
	t.Helper()
	return WorkflowConfigurationV1{
		Schema: SchemaWorkflowConfigurationV1, Repository: workflowTestRepository(),
		Policy: workflowTestPolicy(t), PolicyEventID: workflowTestEvent,
		InitialStateID: "backlog",
		States: []WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: StatusBacklog},
			{ID: "done", Name: "Done", Category: StatusCompleted},
			{ID: "started", Name: "In Progress", Category: StatusStarted},
		},
		Priorities: []WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical", Alias: "p0"}, {Value: 1, Name: "High", Alias: "p1"},
			{Value: 2, Name: "Medium", Alias: "p2"}, {Value: 3, Name: "Low", Alias: "p3"},
			{Value: 4, Name: "Backlog Priority", Alias: "p4"},
		},
		Labels: []WorkflowLabelDefinition{
			{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "kind-feature", Name: "Feature", CompatibilityLabel: "feature"},
		},
		LabelGroups: []WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"kind-bug", "kind-feature"}, RequiredOne: true},
		},
		Transitions: []WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []WorkflowActorRequirement{WorkflowActorAnyAuthorized}},
			{FromStateID: "started", ToStateID: "done", Actors: []WorkflowActorRequirement{WorkflowActorAssignedWorker, WorkflowActorMaintainer}},
		},
	}
}

func TestWorkflowConfigurationCanonicalRoundTrip(t *testing.T) {
	configuration := workflowTestConfiguration(t)
	canonical, err := CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowConfiguration(canonical); err != nil {
		t.Fatalf("canonical configuration must validate: %v", err)
	}
	entity, err := BuildWorkflowConfigurationEntity(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != EntityWorkflowConfiguration || entity.ID != WorkflowConfigurationEntityID || entity.Scope != workflowTestRepository() {
		t.Fatalf("entity identity=%+v", entity)
	}
	decoded, err := DecodeWorkflowConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.InitialStateID != "backlog" || len(decoded.States) != 3 || len(decoded.Transitions) != 2 {
		t.Fatalf("decoded=%+v", decoded)
	}
	d, err := WorkflowConfigurationDValue(workflowTestRepository())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d, "workflow:") || !strings.HasSuffix(d, ":current") {
		t.Fatalf("d=%q", d)
	}
}

func TestWorkflowConfigurationRequiresCanonicalOrdering(t *testing.T) {
	configuration := workflowTestConfiguration(t)
	configuration.States[0], configuration.States[1] = configuration.States[1], configuration.States[0]
	if err := ValidateWorkflowConfiguration(configuration); err == nil {
		t.Fatal("unsorted states must be refused as non-canonical")
	}
	sorted, err := CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowConfiguration(sorted); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowConfigurationRefusals(t *testing.T) {
	team := workflowTestTeam(t)
	cases := map[string]func(*WorkflowConfigurationV1){
		"unknown schema":         func(c *WorkflowConfigurationV1) { c.Schema = "manifest.workflow-configuration.v2" },
		"duplicate state id":     func(c *WorkflowConfigurationV1) { c.States[1].ID = "backlog" },
		"duplicate state name":   func(c *WorkflowConfigurationV1) { c.States[1].Name = "backlog" },
		"unknown category":       func(c *WorkflowConfigurationV1) { c.States[0].Category = StatusCategory("wip") },
		"missing initial state":  func(c *WorkflowConfigurationV1) { c.InitialStateID = "triage" },
		"disabled initial state": func(c *WorkflowConfigurationV1) { c.States[0].Disabled = true },
		"priority gap": func(c *WorkflowConfigurationV1) {
			c.Priorities = c.Priorities[:4]
		},
		"priority duplicate value": func(c *WorkflowConfigurationV1) { c.Priorities[4].Value = 3 },
		"priority alias collision": func(c *WorkflowConfigurationV1) { c.Priorities[1].Alias = "p0" },
		"self loop": func(c *WorkflowConfigurationV1) {
			c.Transitions[0].ToStateID = c.Transitions[0].FromStateID
		},
		"dangling transition": func(c *WorkflowConfigurationV1) { c.Transitions[0].ToStateID = "archived" },
		"transition to disabled state": func(c *WorkflowConfigurationV1) {
			c.States[2].Disabled = true
		},
		"empty actors":            func(c *WorkflowConfigurationV1) { c.Transitions[0].Actors = nil },
		"unknown actor":           func(c *WorkflowConfigurationV1) { c.Transitions[0].Actors[0] = "release-manager" },
		"unknown group label":     func(c *WorkflowConfigurationV1) { c.LabelGroups[0].LabelIDs[0] = "kind-chore" },
		"duplicate compatibility": func(c *WorkflowConfigurationV1) { c.Labels[1].CompatibilityLabel = "bug" },
		"overlapping groups": func(c *WorkflowConfigurationV1) {
			c.LabelGroups = append(c.LabelGroups, WorkflowLabelGroup{ID: "second", Name: "Second", LabelIDs: []string{"kind-bug"}})
		},
		"required-one all disabled": func(c *WorkflowConfigurationV1) {
			c.Labels[0].Disabled, c.Labels[1].Disabled = true, true
		},
		"team not anchored in repository": func(c *WorkflowConfigurationV1) {
			c.Team = team
			c.Repository = "30617:" + workflowTestSigner + ":other"
		},
		"policy pins another repository": func(c *WorkflowConfigurationV1) {
			c.Policy = "30910:" + workflowTestOwner + ":policy:other:current"
		},
		"uppercase policy event id": func(c *WorkflowConfigurationV1) {
			c.PolicyEventID = strings.Repeat("A", 64)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			configuration := workflowTestConfiguration(t)
			mutate(&configuration)
			if _, err := CanonicalWorkflowConfigurationV1(configuration); err == nil {
				t.Fatalf("%s must be refused", name)
			}
		})
	}
}

func TestWorkflowConfigurationTeamScope(t *testing.T) {
	team := workflowTestTeam(t)
	configuration := workflowTestConfiguration(t)
	configuration.Team = team
	entity, err := BuildWorkflowConfigurationEntity(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Scope != team {
		t.Fatalf("scope=%q", entity.Scope)
	}
	coordinate, err := WorkflowConfigurationCoordinate(workflowTestSigner, team)
	if err != nil {
		t.Fatal(err)
	}
	scope, repository, parsedTeam, err := ParseWorkflowConfigurationCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if scope != team || parsedTeam != team || repository != workflowTestRepository() {
		t.Fatalf("scope=%q repository=%q team=%q", scope, repository, parsedTeam)
	}
}

func TestWorkflowConfigurationGraphCyclesAreLegal(t *testing.T) {
	configuration := workflowTestConfiguration(t)
	configuration.Transitions = append(configuration.Transitions, WorkflowTransition{
		FromStateID: "done", ToStateID: "started", Actors: []WorkflowActorRequirement{WorkflowActorMaintainer},
	})
	if _, err := CanonicalWorkflowConfigurationV1(configuration); err != nil {
		t.Fatalf("reopen-style cycles are legal: %v", err)
	}
}

func TestWorkflowRevisionSuccession(t *testing.T) {
	previous := workflowTestConfiguration(t)
	canonicalPrevious, err := CanonicalWorkflowConfigurationV1(previous)
	if err != nil {
		t.Fatal(err)
	}

	disabled := workflowTestConfiguration(t)
	disabled.States[1].Disabled = true
	disabled.Transitions = disabled.Transitions[:1]
	canonicalDisabled, err := CanonicalWorkflowConfigurationV1(disabled)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowRevisionSuccession(canonicalPrevious, canonicalDisabled); err != nil {
		t.Fatalf("disabling a state is a legal succession: %v", err)
	}

	removed := workflowTestConfiguration(t)
	removed.States = removed.States[:2]
	removed.Transitions = nil
	canonicalRemoved, err := CanonicalWorkflowConfigurationV1(removed)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowRevisionSuccession(canonicalPrevious, canonicalRemoved); err == nil {
		t.Fatal("removing a state must be refused")
	}

	recategorized := workflowTestConfiguration(t)
	recategorized.States[1].Category = StatusCanceled
	canonicalRecategorized, err := CanonicalWorkflowConfigurationV1(recategorized)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowRevisionSuccession(canonicalPrevious, canonicalRecategorized); err == nil {
		t.Fatal("changing a state category must be refused")
	}

	relabeled := workflowTestConfiguration(t)
	relabeled.Labels[0].CompatibilityLabel = "defect"
	canonicalRelabeled, err := CanonicalWorkflowConfigurationV1(relabeled)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowRevisionSuccession(canonicalPrevious, canonicalRelabeled); err == nil {
		t.Fatal("changing a compatibility label must be refused")
	}
}

func TestRepositoryPolicyWorkflowMode(t *testing.T) {
	policy := RepositoryPolicy{
		Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: RepositoryCoordinationPolicy{
			Mode: CoordinationCoordinated, Authorities: []string{workflowTestAuthority()},
			DefaultLeaseSeconds: 60, MaxLeaseSeconds: 120,
		},
	}
	if err := ValidateRepositoryPolicy(policy); err != nil {
		t.Fatalf("policies without workflow_mode remain valid: %v", err)
	}
	if policy.ResolvedWorkflowMode() != WorkflowModeUnset {
		t.Fatal("absent workflow_mode must resolve to unset")
	}
	policy.WorkflowMode = WorkflowModeRequired
	if err := ValidateRepositoryPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if policy.ResolvedWorkflowMode() != WorkflowModeRequired {
		t.Fatal("required workflow_mode must resolve to required")
	}
	policy.WorkflowMode = WorkflowMode("optional")
	if err := ValidateRepositoryPolicy(policy); err == nil {
		t.Fatal("unknown workflow_mode must be refused")
	}

	encoded, err := json.Marshal(RepositoryPolicy{Schema: SchemaRepositoryPolicyV1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "workflow_mode") {
		t.Fatalf("workflow_mode must stay absent when unset: %s", encoded)
	}
}
