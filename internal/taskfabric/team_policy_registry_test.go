package taskfabric

import (
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TestTeamPolicyMethodsResolveThroughTheRegistry proves every new CLI operation
// reaches a ContextVM method through the one authoritative mapping. A CLI
// operation with no descriptor is a command that can never be served.
func TestTeamPolicyMethodsResolveThroughTheRegistry(t *testing.T) {
	operations := map[string]string{
		"org-publish": "org/publish", "org-get": "org/get", "org-list": "org/list",
		"team-publish": "team/publish", "team-get": "team/get", "team-list": "team/list",
		"grant-issue": "grant/issue", "grant-delegate": "grant/delegate", "grant-revoke": "grant/revoke",
		"grant-rotate-key": "grant/rotate-key", "grant-list": "grant/list", "grant-check": "grant/check",
	}
	for operation, method := range operations {
		resolved, ok := MethodNameForCLIOperation(operation)
		if !ok || resolved != method {
			t.Fatalf("CLI operation %q resolved to %q (%t), want %q", operation, resolved, ok, method)
		}
		descriptor, ok := methodDescriptor(method)
		if !ok {
			t.Fatalf("method %q has no descriptor", method)
		}
		if len(descriptor.AllowedRoles) == 0 {
			t.Fatalf("method %q lists no roles, so nothing could ever call it", method)
		}
		if descriptor.OfflineQueue != OfflineQueueNever {
			t.Fatalf("method %q is offline-queueable; team policy depends on current evidence", method)
		}
		if !supportedMethod(method) {
			t.Fatalf("method %q is not served", method)
		}
	}
}

// TestTeamPolicyMutationsDeclareTheirKind proves the publication methods route
// to the team-policy preparer rather than falling through to task handling.
func TestTeamPolicyMutationsDeclareTheirKind(t *testing.T) {
	mutations := []string{"org/publish", "team/publish", "grant/issue", "grant/delegate", "grant/revoke", "grant/rotate-key"}
	for _, method := range mutations {
		descriptor, ok := methodDescriptor(method)
		if !ok || descriptor.Mutation != MutationTeamPolicy {
			t.Fatalf("method %q mutation = %q, want %q", method, descriptor.Mutation, MutationTeamPolicy)
		}
	}
	queries := []string{"org/get", "org/list", "team/get", "team/list", "grant/list", "grant/check"}
	for _, method := range queries {
		descriptor, ok := methodDescriptor(method)
		if !ok || descriptor.Mutation != MutationNone {
			t.Fatalf("query %q declares mutation %q", method, descriptor.Mutation)
		}
	}
}

// TestGrantMethodScopesRefuseAliases is the item-1 deferral landed: a grant may
// only name a canonical registry method, never one of its aliases.
func TestGrantMethodScopesRefuseAliases(t *testing.T) {
	aliases := []string{}
	for _, descriptor := range MethodDescriptors() {
		aliases = append(aliases, descriptor.Aliases...)
	}
	if len(aliases) == 0 {
		t.Fatal("the registry declares no aliases, so this rule would prove nothing")
	}
	for _, alias := range aliases {
		if CanonicalMethodName(alias) {
			t.Fatalf("alias %q was accepted as a canonical method name", alias)
		}
		err := ValidateGrantMethodScopes([]string{alias})
		if err == nil {
			t.Fatalf("grant method scope accepted alias %q", alias)
		}
		if !strings.Contains(err.Error(), "alias") {
			t.Fatalf("alias refusal for %q does not name the reason: %v", alias, err)
		}
		// The alias still resolves as a method: this rule is about scope
		// vocabulary, not about breaking a supported call.
		if !supportedMethod(alias) {
			t.Fatalf("alias %q stopped resolving as a method", alias)
		}
	}
	for _, descriptor := range MethodDescriptors() {
		if !CanonicalMethodName(descriptor.Name) {
			t.Fatalf("canonical method %q was refused", descriptor.Name)
		}
		if err := ValidateGrantMethodScopes([]string{descriptor.Name}); err != nil {
			t.Fatalf("canonical method %q refused as a grant scope: %v", descriptor.Name, err)
		}
	}
	if err := ValidateGrantMethodScopes([]string{"task/does-not-exist"}); err == nil {
		t.Fatal("an unregistered method was accepted as a grant scope")
	}
}

// TestServiceRolesForGrantRoles pins the role matrix cell by cell.
func TestServiceRolesForGrantRoles(t *testing.T) {
	cases := map[protocol.GrantRole][]Role{
		protocol.GrantRoleAdmin:             {RoleAdmin},
		protocol.GrantRoleOperator:          {RoleOperator},
		protocol.GrantRoleOrganizationAdmin: {RoleOperator},
		protocol.GrantRoleMaintainer:        {RoleMaintainer},
		protocol.GrantRoleTeamLead:          {RoleMaintainer},
		protocol.GrantRoleDispatcher:        {RoleDispatcher},
		// A triager narrows onto both roles. RoleTriager is what the triage
		// descriptors list; RoleDispatcher is what accepting a request needs,
		// because acceptance converts through the ordinary task/create path.
		// Before RoleTriager existed the coordinator refused a triager outright
		// while the indexer required exactly that role, so the only principal
		// who could complete a triage was the repository owner.
		protocol.GrantRoleTriager:    {RoleDispatcher, RoleTriager},
		protocol.GrantRoleWorker:     {RoleWorker},
		protocol.GrantRoleTeamMember: {RoleWorker},
		protocol.GrantRoleReviewer:   {RoleReviewer},
		protocol.GrantRoleReadOnly:   {RoleReadOnly},
		protocol.GrantRoleTeamGuest:  {RoleGuest},
		// Phase 3 gives integration-bot its own service role. It confers nothing
		// on its own: resolveSignedAuthority drops it unless the resolved grant
		// carries an app installation, and the descriptors listing it are
		// exactly the union of the v1 scope profiles.
		protocol.GrantRoleIntegrationBot: {RoleIntegrationBot},
		// The notification worker maps onto its own service role and onto
		// nothing else. It is the one Phase 2 role that authorizes anything,
		// and it authorizes exactly the one method that lists it: mapping it
		// onto an existing role would have handed private delivery to every
		// admin and operator who already held a broader one.
		protocol.GrantRoleNotificationWorker: {RoleNotificationWorker},
	}
	for role, want := range cases {
		got := ServiceRolesForGrantRoles([]protocol.GrantRole{role})
		if len(got) != len(want) {
			t.Fatalf("role %q mapped to %v, want %v", role, got, want)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Fatalf("role %q mapped to %v, want %v", role, got, want)
			}
		}
	}

	// organization-owner is implicit repository ownership. The protocol refuses
	// it in a signed grant, and it must not appear here either.
	if roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleOrganizationOwner}); len(roles) != 0 {
		t.Fatalf("organization-owner mapped to %v", roles)
	}

	// Every grantable signed role must be covered, so a newly added role cannot
	// silently map to nothing without this test naming it.
	uncovered := []string{}
	for _, role := range protocol.GrantRoles() {
		if !role.Grantable() {
			continue
		}
		if _, present := cases[role]; !present {
			uncovered = append(uncovered, string(role))
		}
	}
	sort.Strings(uncovered)
	if len(uncovered) != 0 {
		t.Fatalf("signed roles have no pinned service mapping: %v", uncovered)
	}

	// The union of several roles is the union of their mappings.
	combined := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTeamMember})
	if len(combined) != 2 || combined[0] != RoleMaintainer || combined[1] != RoleWorker {
		t.Fatalf("combined roles = %v", combined)
	}
}
