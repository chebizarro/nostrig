package workflow

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func enforcementConfiguration(t *testing.T) protocol.WorkflowConfigurationV1 {
	t.Helper()
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	configuration := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: repository,
		Policy: "30910:" + strings.Repeat("a", 64) + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "done", Name: "Done", Category: protocol.StatusCompleted},
			{ID: "retired", Name: "Retired", Category: protocol.StatusCanceled, Disabled: true},
			{ID: "review", Name: "Review", Category: protocol.StatusStarted},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical", Alias: "urgent"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "kind-bug", Name: "Bug", CompatibilityLabel: "bug"},
			{ID: "kind-feature", Name: "Feature", CompatibilityLabel: "feature"},
			{ID: "kind-legacy", Name: "Legacy", CompatibilityLabel: "legacy", Disabled: true},
		},
		LabelGroups: []protocol.WorkflowLabelGroup{
			{ID: "kind", Name: "Kind", LabelIDs: []string{"kind-bug", "kind-feature", "kind-legacy"}, RequiredOne: true},
		},
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
			{FromStateID: "review", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorReviewer}},
			{FromStateID: "review", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorCoordinator, protocol.WorkflowActorMaintainer}},
			{FromStateID: "started", ToStateID: "review", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAssignedWorker}},
		},
	}
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(configuration)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func task(state, status string, category protocol.StatusCategory, labels ...string) protocol.TaskStateV3 {
	return protocol.TaskStateV3{
		ID: "task-1", WorkflowStateID: state, Status: status, StatusCategory: category, LabelIDs: labels,
	}
}

// TestEnforcementTransitionGraph proves configured edges are the whole answer:
// a declared edge is legal, an undeclared one is not, and a cycle back to an
// earlier state is ordinary rather than special.
func TestEnforcementTransitionGraph(t *testing.T) {
	configuration := enforcementConfiguration(t)
	actor := ActorContext{Caller: "caller", Roles: []string{"maintainer"}}

	allowed := ValidateMutation(configuration, MutationRequest{
		Task: task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"), DestinationStateID: "started",
	}, actor)
	if !allowed.Allowed() || allowed.DestinationStatus != "Started" || allowed.DestinationCategory != protocol.StatusStarted {
		t.Fatalf("declared edge decision=%#v", allowed)
	}

	refused := ValidateMutation(configuration, MutationRequest{
		Task: task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"), DestinationStateID: "done",
	}, actor)
	if refused.Reason != ReasonTransitionDenied || len(refused.LegalDestinations) != 1 || refused.LegalDestinations[0] != "started" {
		t.Fatalf("undeclared edge decision=%#v", refused)
	}

	cycle := ValidateMutation(configuration, MutationRequest{
		Task: task("review", "Review", protocol.StatusStarted, "kind-bug"), DestinationStateID: "started",
	}, actor)
	if !cycle.Allowed() || cycle.MatchedActor != protocol.WorkflowActorMaintainer {
		t.Fatalf("cycle decision=%#v", cycle)
	}

	disabled := ValidateMutation(configuration, MutationRequest{
		Task: task("review", "Review", protocol.StatusStarted, "kind-bug"), DestinationStateID: "retired",
	}, actor)
	if disabled.Reason != ReasonTransitionDenied && disabled.Reason != ReasonStateDisabled {
		t.Fatalf("disabled destination decision=%#v", disabled)
	}

	unknown := ValidateMutation(configuration, MutationRequest{
		Task: task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"), DestinationStateID: "shipped",
	}, actor)
	if unknown.Reason != ReasonStateUnknown {
		t.Fatalf("unknown destination decision=%#v", unknown)
	}
}

// TestEnforcementActorRequirements walks the whole actor vocabulary.
func TestEnforcementActorRequirements(t *testing.T) {
	configuration := enforcementConfiguration(t)
	assigned := task("started", "Started", protocol.StatusStarted, "kind-bug")
	assigned.Assignee = "worker-a"

	for name, test := range map[string]struct {
		from, to string
		task     protocol.TaskStateV3
		actor    ActorContext
		matched  protocol.WorkflowActorRequirement
		allowed  bool
	}{
		"any authorized": {
			from: "backlog", to: "started", task: task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"),
			actor: ActorContext{Caller: "anyone"}, matched: protocol.WorkflowActorAnyAuthorized, allowed: true,
		},
		"assigned worker by identity": {
			from: "started", to: "review", task: assigned,
			actor: ActorContext{Caller: "device", WorkerIdentity: "worker-a"}, matched: protocol.WorkflowActorAssignedWorker, allowed: true,
		},
		"another worker": {
			from: "started", to: "review", task: assigned,
			actor: ActorContext{Caller: "worker-b", WorkerIdentity: "worker-b"}, allowed: false,
		},
		"unassigned task": {
			from: "started", to: "review", task: task("started", "Started", protocol.StatusStarted, "kind-bug"),
			actor: ActorContext{Caller: "worker-a", WorkerIdentity: "worker-a"}, allowed: false,
		},
		"reviewer": {
			from: "review", to: "done", task: task("review", "Review", protocol.StatusStarted, "kind-bug"),
			actor: ActorContext{Caller: "r", Roles: []string{"reviewer"}}, matched: protocol.WorkflowActorReviewer, allowed: true,
		},
		"worker is not a reviewer": {
			from: "review", to: "done", task: task("review", "Review", protocol.StatusStarted, "kind-bug"),
			actor: ActorContext{Caller: "w", Roles: []string{"worker"}}, allowed: false,
		},
		"coordinator capability": {
			from: "review", to: "started", task: task("review", "Review", protocol.StatusStarted, "kind-bug"),
			actor:   ActorContext{Caller: "c", Capabilities: []materializer.AuthorityCapability{materializer.CapabilityCoordination}},
			matched: protocol.WorkflowActorCoordinator, allowed: true,
		},
		"admin is not a coordinator": {
			from: "review", to: "started", task: task("review", "Review", protocol.StatusStarted, "kind-bug"),
			actor: ActorContext{Caller: "a", Roles: []string{"admin"}}, matched: protocol.WorkflowActorMaintainer, allowed: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			decision := ValidateMutation(configuration, MutationRequest{Task: test.task, DestinationStateID: test.to}, test.actor)
			if decision.Allowed() != test.allowed {
				t.Fatalf("decision=%#v", decision)
			}
			if test.allowed && decision.MatchedActor != test.matched {
				t.Fatalf("matched actor=%q want %q", decision.MatchedActor, test.matched)
			}
			if !test.allowed && decision.Reason != ReasonActorDenied {
				t.Fatalf("reason=%q want %q", decision.Reason, ReasonActorDenied)
			}
		})
	}
}

// TestEnforcementRefusesCategorySpoofing proves a caller cannot relabel a
// state's category by asserting a different one in the same mutation.
func TestEnforcementRefusesCategorySpoofing(t *testing.T) {
	configuration := enforcementConfiguration(t)
	decision := ValidateMutation(configuration, MutationRequest{
		Task:               task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"),
		DestinationStateID: "started", DesiredCategory: protocol.StatusCompleted,
	}, ActorContext{Caller: "caller"})
	if decision.Reason != ReasonCategoryMismatch {
		t.Fatalf("decision=%#v", decision)
	}
}

// TestEnforcementInitialStateAndLegacyMapping proves a create lands in the
// configured initial state and that a task predating the configuration is
// mapped only when the mapping is unambiguous.
func TestEnforcementInitialStateAndLegacyMapping(t *testing.T) {
	configuration := enforcementConfiguration(t)
	created := ValidateMutation(configuration, MutationRequest{
		Create: true, Task: protocol.TaskStateV3{ID: "task-1"}, DesiredStatus: "open",
		Labels: LabelDelta{Add: []string{"kind-bug"}},
	}, ActorContext{Caller: "caller"})
	if !created.Allowed() || created.DestinationStateID != "backlog" {
		t.Fatalf("create decision=%#v", created)
	}

	named := ValidateMutation(configuration, MutationRequest{
		Create: true, Task: protocol.TaskStateV3{ID: "task-1"}, DesiredStatus: "Review",
		Labels: LabelDelta{Add: []string{"kind-bug"}},
	}, ActorContext{Caller: "caller"})
	if !named.Allowed() || named.DestinationStateID != "review" {
		t.Fatalf("named create decision=%#v", named)
	}

	// A legacy task carrying only a raw status maps when exactly one state
	// matches and is refused when the category is shared by several.
	ambiguous := ValidateMutation(configuration, MutationRequest{
		Task: task("", "in_progress", protocol.StatusStarted, "kind-bug"), DestinationStateID: "review",
	}, ActorContext{Caller: "caller"})
	if ambiguous.Reason != ReasonStateUnknown {
		t.Fatalf("ambiguous legacy mapping decision=%#v", ambiguous)
	}
	unique := ValidateMutation(configuration, MutationRequest{
		Task: task("", "backlog", protocol.StatusBacklog, "kind-bug"), DestinationStateID: "started",
	}, ActorContext{Caller: "caller"})
	if !unique.Allowed() || unique.SourceStateID != "backlog" {
		t.Fatalf("unique legacy mapping decision=%#v", unique)
	}
}

// TestEnforcementPriority proves aliases are display metadata and that stored
// priorities stay the canonical numeric levels.
func TestEnforcementPriority(t *testing.T) {
	configuration := enforcementConfiguration(t)
	for value, allowed := range map[int32]bool{0: true, 4: true, 9: false, 5: false} {
		priority := value
		decision := ValidateMutation(configuration, MutationRequest{
			Task: task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug"), Priority: &priority,
		}, ActorContext{Caller: "caller"})
		if decision.Allowed() != allowed {
			t.Fatalf("priority %d decision=%#v", value, decision)
		}
		if !allowed && decision.Reason != ReasonPriorityInvalid {
			t.Fatalf("priority %d reason=%q", value, decision.Reason)
		}
	}
}

// TestEnforcementLabelGroups proves the batch is judged on its final state, and
// that labels outside the configuration are left alone.
func TestEnforcementLabelGroups(t *testing.T) {
	configuration := enforcementConfiguration(t)
	current := task("backlog", "Backlog", protocol.StatusBacklog, "kind-bug", "team-internal")

	// An atomic replacement inside one group is legal however its parts are
	// ordered: the removal and the addition are one batch.
	swap := ValidateMutation(configuration, MutationRequest{
		Task: current, Labels: LabelDelta{Add: []string{"kind-feature"}, Remove: []string{"kind-bug"}},
	}, ActorContext{Caller: "caller"})
	if !swap.Allowed() {
		t.Fatalf("atomic replacement decision=%#v", swap)
	}
	if len(swap.FinalLabelIDs) != 2 || swap.FinalLabelIDs[0] != "kind-feature" || swap.FinalLabelIDs[1] != "team-internal" {
		t.Fatalf("final labels=%v", swap.FinalLabelIDs)
	}

	for name, test := range map[string]struct {
		delta  LabelDelta
		reason Reason
	}{
		"two labels from one group": {delta: LabelDelta{Add: []string{"kind-feature"}}, reason: ReasonLabelGroupExclusive},
		"dropping the required one": {delta: LabelDelta{Remove: []string{"kind-bug"}}, reason: ReasonLabelGroupRequiredOne},
		"unknown configured label":  {delta: LabelDelta{Set: &[]string{"kind-unknown"}}, reason: ReasonLabelUnknown},
		"disabled label":            {delta: LabelDelta{Add: []string{"kind-legacy"}}, reason: ReasonLabelUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			decision := ValidateMutation(configuration, MutationRequest{Task: current, Labels: test.delta}, ActorContext{Caller: "caller"})
			if decision.Reason != test.reason {
				t.Fatalf("decision=%#v want %q", decision, test.reason)
			}
		})
	}

	// The compatibility surface names labels by their legacy spelling and obeys
	// the same group, while labels the configuration never mentions survive.
	compatibility := []string{"feature", "unmanaged"}
	projected := ValidateMutation(configuration, MutationRequest{
		Task: current, Labels: LabelDelta{CompatibilityLabels: &compatibility},
	}, ActorContext{Caller: "caller"})
	if !projected.Allowed() {
		t.Fatalf("compatibility decision=%#v", projected)
	}
	if got := CompatibilityLabels(configuration, projected.FinalLabelIDs); len(got) != 1 || got[0] != "feature" {
		t.Fatalf("compatibility labels=%v", got)
	}

	both := []string{"bug", "feature"}
	conflict := ValidateMutation(configuration, MutationRequest{
		Task: current, Labels: LabelDelta{CompatibilityLabels: &both},
	}, ActorContext{Caller: "caller"})
	if conflict.Reason != ReasonLabelGroupExclusive {
		t.Fatalf("compatibility conflict decision=%#v", conflict)
	}
}

// TestEnforcementIgnoresLabelsWhenNoneAreConfigured proves a configuration that
// says nothing about labels does not start refusing them.
func TestEnforcementIgnoresLabelsWhenNoneAreConfigured(t *testing.T) {
	configuration := enforcementConfiguration(t)
	configuration.Labels, configuration.LabelGroups = nil, nil
	decision := ValidateMutation(configuration, MutationRequest{
		Task: task("backlog", "Backlog", protocol.StatusBacklog), Labels: LabelDelta{Add: []string{"anything"}},
	}, ActorContext{Caller: "caller"})
	if !decision.Allowed() {
		t.Fatalf("decision=%#v", decision)
	}
}
