package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// dispatchProbe is one method call made the way a served client makes it: as a
// ContextVM intent through HandleIntent, so authorization runs exactly where it
// runs in production.
type dispatchProbe struct {
	method string
	params map[string]any
	// downstream is the refusal a correctly authorized call reaches. Its
	// presence is the proof that authorization allowed the call: an
	// authorization denial never gets far enough to produce it.
	downstream string
}

func (f *teamPolicyFixture) organizationEvent(t *testing.T, repository string) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	event, err := nip34.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{repository},
		Policy:           "30910:" + f.owner + ":" + policyD, PolicyEventID: f.policyEvent,
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.ownerKey)
}

func (f *teamPolicyFixture) teamEvent(t *testing.T) *gonostr.Event {
	t.Helper()
	event, err := nip34.BuildTeamEntityEvent(f.teamPayload(protocol.VisibilityPublic, 0, ""), f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.ownerKey)
}

func (f *teamPolicyFixture) dispatchHandler(caller string) (*Handler, *captureAudit) {
	audit := &captureAudit{}
	handler := &Handler{
		Ledger:    &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}},
		RepoAddrs: []string{f.repository},
		ACL:       map[string]CallerPolicy{caller: {Roles: []Role{RoleAdmin}, Repositories: []string{f.repository}}},
		Audit:     audit,
	}
	return handler, audit
}

func (f *teamPolicyFixture) dispatch(t *testing.T, handler *Handler, caller gonostr.PubKey, probe dispatchProbe) string {
	t.Helper()
	request, err := nip34.BuildContextVMCommand(probe.method, "server", probe.params, f.at)
	if err != nil {
		t.Fatal(err)
	}
	request.ID, request.PubKey = testID(7), caller
	response, err := handler.HandleIntent(context.Background(), request, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return response.Content
}

// TestTeamPolicyFamiliesAuthorizeThroughDispatch is the regression for
// nostrig-xuf: every org, team, and grant method was denied with
// repo_unresolved because its resource had no repository-resolution case. The
// 2xg tests exercised preparers directly, so no test ever called these methods
// the way a client does.
func TestTeamPolicyFamiliesAuthorizeThroughDispatch(t *testing.T) {
	f := newTeamPolicyFixture(t)
	caller := f.owner
	handler, audit := f.dispatchHandler(caller)
	organizationEvent := f.organizationEvent(t, f.repository)
	teamEvent := f.teamEvent(t)
	securityEvent := f.grantEvent(t, f.member)

	probes := []dispatchProbe{
		{"org/publish", map[string]any{"repo_addr": f.repository, "organization_event": organizationEvent}, "durable dual-write execution"},
		{"org/get", map[string]any{"repo_addr": f.repository, "organization": f.organization}, "team policy index is unavailable"},
		{"org/list", map[string]any{"repo_addr": f.repository}, "team policy index is unavailable"},
		{"team/publish", map[string]any{"repo_addr": f.repository, "team_event": teamEvent}, "durable dual-write execution"},
		{"team/get", map[string]any{"repo_addr": f.repository, "team": f.team}, "team policy index is unavailable"},
		{"team/list", map[string]any{"repo_addr": f.repository, "organization": f.organization}, "team policy index is unavailable"},
		{"grant/issue", map[string]any{"repo_addr": f.repository, "team": f.team, "security_event": securityEvent}, "durable dual-write execution"},
		{"grant/delegate", map[string]any{"repo_addr": f.repository, "team": f.team, "security_event": securityEvent}, "durable dual-write execution"},
		{"grant/revoke", map[string]any{"repo_addr": f.repository, "team": f.team, "security_event": securityEvent}, "durable dual-write execution"},
		{"grant/rotate-key", map[string]any{"repo_addr": f.repository, "team": f.team, "security_event": securityEvent}, "durable dual-write execution"},
		{"grant/list", map[string]any{"repo_addr": f.repository, "team": f.team}, "team policy index is unavailable"},
		{"grant/check", map[string]any{"repo_addr": f.repository, "signer": f.member, "team": f.team}, "team policy index is unavailable"},
	}
	for _, probe := range probes {
		t.Run(probe.method, func(t *testing.T) {
			before := len(audit.records)
			content := f.dispatch(t, handler, f.ownerKey.Public(), probe)
			if strings.Contains(content, "repo_unresolved") || strings.Contains(content, "method_denied") {
				t.Fatalf("%s was refused before it could run: %s", probe.method, content)
			}
			if !strings.Contains(content, probe.downstream) {
				t.Fatalf("%s response=%s want downstream refusal %q", probe.method, content, probe.downstream)
			}
			records := audit.records[before:]
			if len(records) != 1 || records[0].Decision != "allow" || records[0].RepoAddr != f.repository {
				t.Fatalf("%s audit=%+v", probe.method, records)
			}
		})
	}
}

// TestTeamPolicyDispatchRefusesForeignAnchors proves the derived anchor is a
// real check rather than a formality: a caller authorized for one repository
// cannot act on coordinates rooted in another.
func TestTeamPolicyDispatchRefusesForeignAnchors(t *testing.T) {
	f := newTeamPolicyFixture(t)
	handler, _ := f.dispatchHandler(f.owner)
	foreignRepository := "30617:" + f.authority + ":other"
	foreignOrganization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.authority, foreignRepository, "other")
	if err != nil {
		t.Fatal(err)
	}
	foreignTeam, err := protocol.EntityCoordinate(protocol.EntityTeam, f.authority, foreignOrganization, "other")
	if err != nil {
		t.Fatal(err)
	}

	probes := []dispatchProbe{
		{"org/publish", map[string]any{"repo_addr": f.repository, "organization_event": f.organizationEvent(t, foreignRepository)}, ""},
		{"org/get", map[string]any{"repo_addr": f.repository, "organization": foreignOrganization}, ""},
		{"team/get", map[string]any{"repo_addr": f.repository, "team": foreignTeam}, ""},
		{"grant/issue", map[string]any{"repo_addr": f.repository, "team": foreignTeam, "security_event": f.grantEvent(t, f.member)}, ""},
		{"grant/list", map[string]any{"repo_addr": f.repository, "team": foreignTeam}, ""},
	}
	for _, probe := range probes {
		t.Run(probe.method, func(t *testing.T) {
			content := f.dispatch(t, handler, f.ownerKey.Public(), probe)
			if !strings.Contains(content, "repo_unresolved") {
				t.Fatalf("%s must refuse a foreign anchor: %s", probe.method, content)
			}
		})
	}
}

// TestGateRespondAuthorizesThroughDispatch covers the third resource the same
// omission affected: molecule/gate-respond was unreachable for the same reason
// the team-policy families were.
func TestGateRespondAuthorizesThroughDispatch(t *testing.T) {
	f := newTeamPolicyFixture(t)
	handler, audit := f.dispatchHandler(f.owner)
	value, err := json.Marshal(protocol.GateResponseV1{
		Schema: protocol.SchemaGateResponseV1, RunID: "run-1", GateID: "gate-1",
		Decision: protocol.GateDecisionApproved, ExpectedProofRevision: strings.Repeat("e", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	build := func(repository string) *gonostr.Event {
		policyD, dErr := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if dErr != nil {
			t.Fatal(dErr)
		}
		event, buildErr := nip34.BuildManifestOperationEvent(protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: protocol.DomainGate, Op: protocol.OpGateRespond,
			Repository: repository, TaskID: "task-1", Policy: "30910:" + f.owner + ":" + policyD,
			PolicyEventID: f.policyEvent, Value: value,
		}, f.at)
		if buildErr != nil {
			t.Fatal(buildErr)
		}
		return f.sign(t, event, f.ownerKey)
	}

	before := len(audit.records)
	content := f.dispatch(t, handler, f.ownerKey.Public(), dispatchProbe{
		method: "molecule/gate-respond",
		params: map[string]any{"repo_addr": f.repository, "operation_event": build(f.repository)},
	})
	if strings.Contains(content, "repo_unresolved") || !strings.Contains(content, "dual-write execution") {
		t.Fatalf("gate response was refused before it could run: %s", content)
	}
	if records := audit.records[before:]; len(records) != 1 || records[0].Decision != "allow" {
		t.Fatalf("audit=%+v", records)
	}

	foreign := f.dispatch(t, handler, f.ownerKey.Public(), dispatchProbe{
		method: "molecule/gate-respond",
		params: map[string]any{"repo_addr": f.repository, "operation_event": build("30617:" + f.authority + ":other")},
	})
	if !strings.Contains(foreign, "repo_unresolved") {
		t.Fatalf("a gate response for another repository must be refused: %s", foreign)
	}
}

// TestEveryRegisteredResourceResolvesAnAuthorizationRepository closes the
// defect class. A resource with no resolveAuthorizationRepo case makes every
// method using it unreachable, and no per-method test would necessarily notice.
func TestEveryRegisteredResourceResolvesAnAuthorizationRepository(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}, Ledger: &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}}
	seen := map[ResourceExpectation]string{}
	for _, descriptor := range MethodDescriptors() {
		if _, exists := seen[descriptor.Resource]; !exists {
			seen[descriptor.Resource] = descriptor.Name
		}
	}
	if len(seen) == 0 {
		t.Fatal("the registry declares no resources")
	}
	for resource, method := range seen {
		_, _, err := handler.resolveAuthorizationRepo(context.Background(), method, map[string]any{})
		if errors.Is(err, errUnconfiguredMethodResource) {
			t.Fatalf("resource %q (method %q) has no repository-resolution case, so every call to it is denied", resource, method)
		}
	}
}

// TestEveryRegisteredMethodReachesADispatchCase closes the other half of the
// nostrig-xuf defect class.
//
// A resource with no repository-resolution case makes a method unreachable, and
// the test above catches that. A method whose handler has no dispatch case is
// unreachable the same way, from the other end: it authorizes, then falls
// through to the generic task path and fails with a message about a task the
// caller never named. Registering a method before its handler exists is exactly
// how that happens.
func TestEveryRegisteredMethodReachesADispatchCase(t *testing.T) {
	handled := map[methodHandler]bool{}
	for _, descriptor := range MethodDescriptors() {
		handled[descriptor.Handler] = true
	}
	// Every handler the registry names must be one dispatch or durable
	// execution recognizes. The list is explicit rather than reflected so
	// adding a handler forces a deliberate decision about where it is served.
	served := map[methodHandler]bool{
		handleTaskCreate: true, handleClaim: true, handleTaskRelease: true, handleTaskAssign: true,
		handleTaskUpdate: true, handleTaskClose: true, handleEpicCloseEligible: true,
		handleTaskRichMutation: true, handleTaskSupersede: true, handleTaskQualityStatus: true,
		handleCommentMutation: true, handleQueueEnqueue: true, handleQueueList: true,
		handleMemoryMutation: true, handleMemoryQuery: true, handleFormulaPublish: true,
		handleMoleculePour: true, handleMoleculePromote: true, handleMoleculeBurn: true,
		handleMoleculeGateRespond: true, handleBeadsImport: true, handleBeadsRevert: true,
		handleOrganizationPublish: true, handleTeamPublish: true, handleGrantIssue: true,
		handleGrantDelegate: true, handleGrantRevoke: true, handleGrantRotateKey: true,
		handleTeamPolicyQuery: true, handleWorkflowPublish: true, handleWorkflowQuery: true,
		handleTemplatePublish: true, handleTemplateQuery: true,
		handleProjectPublish: true, handleCustomerPublish: true, handleConversationMutation: true, handleConversationOriginsPublish: true, handleConversationQuery: true, handleSLAPolicyPublish: true, handleSLAPolicyQuery: true, handleIdentityAuthorityPublish: true, handleIdentityBindingPublish: true, handleRoutingRulesPublish: true, handleRoutingRulesQuery: true, handleProjectQuery: true, handleProjectMembership: true,
		handleProjectHealthPublish: true, handleRoadmapQuery: true,
		handleCyclePublish: true, handleCycleQuery: true,
		handleCycleMembership: true, handleCycleRollover: true,
		handleSavedViewPublish: true, handleSavedViewQuery: true, handleViewIntentPublish: true,
		handleDashboardPublish: true, handleDashboardQuery: true,
		handleAppRegistrationPublish: true, handleAppInstall: true,
		handleNotificationPreferencesPublish: true, handleNotificationPreferencesQuery: true,
		handleInboxStatePublish: true, handleInboxQuery: true,
		handleNotificationDeliveryPublish: true,
		handleTriageAccept:                true, handleTriageDecision: true, handleIntakeQuery: true,
		handleTaskQuery:          true,
		handleAbuseBudgetPublish: true, handleAbuseBudgetQuery: true,
		handleRetentionPolicyPublish: true, handleRetentionPolicyQuery: true,
		handleCompactionPublish: true,
	}
	for handler := range handled {
		if !served[handler] {
			t.Fatalf("registry handler %d has no dispatch case, so every method using it is unreachable", handler)
		}
	}
}

// A registered read method must answer, not fall through to a generic error.
// Reads are dispatched by name inside their handler, so a name the handler does
// not know is as unreachable as a missing handler.
func TestEveryProjectReadMethodIsAnsweredByItsHandler(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}}
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Handler != handleProjectQuery {
			continue
		}
		// A repository is supplied because the handler validates it before the
		// name switch; without one every method would stop short of the switch
		// and the rule would pass without ever testing anything.
		_, err := handler.dispatchProjectQuery(context.Background(), descriptor,
			map[string]any{"repo_addr": "30617:" + strings.Repeat("a", 64) + ":manifest"})
		if err != nil && strings.Contains(err.Error(), "unsupported project query") {
			t.Fatalf("read method %q is registered but its handler does not answer it", descriptor.Name)
		}
	}
}

// The same rule for the task read handler. These five methods are the only
// named read capabilities for tasks, so a registered name the handler does not
// answer would leave a grant scope that authorizes nothing.
func TestEveryTaskReadMethodIsAnsweredByItsHandler(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}}
	answered := 0
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Handler != handleTaskQuery {
			continue
		}
		answered++
		if descriptor.Mutation != MutationNone {
			t.Errorf("task read method %q declares mutation %q", descriptor.Name, descriptor.Mutation)
		}
		// A nil task reader is used deliberately: the handler refuses on the
		// missing projection before the name switch, so reaching the switch's
		// default is the only way "unsupported task query" can be produced.
		_, err := handler.dispatchTaskQuery(context.Background(), descriptor,
			map[string]any{"repo_addr": "30617:" + strings.Repeat("a", 64) + ":manifest"})
		if err != nil && strings.Contains(err.Error(), "unsupported task query") {
			t.Fatalf("read method %q is registered but its handler does not answer it", descriptor.Name)
		}
	}
	if answered == 0 {
		t.Fatal("no task read method is registered, so the rule proved nothing")
	}
}

// The same rule for the cycle read handler: a registered name its handler does
// not know is as unreachable as a missing handler.
func TestEveryCycleReadMethodIsAnsweredByItsHandler(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}}
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Handler != handleCycleQuery {
			continue
		}
		_, err := handler.dispatchCycleQuery(context.Background(), descriptor,
			map[string]any{"repo_addr": "30617:" + strings.Repeat("a", 64) + ":manifest"}, time.Unix(1_700_000_000, 0).UTC())
		if err != nil && strings.Contains(err.Error(), "unsupported cycle query") {
			t.Fatalf("read method %q is registered but its handler does not answer it", descriptor.Name)
		}
	}
}
