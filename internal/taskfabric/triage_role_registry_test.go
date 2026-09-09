package taskfabric

import (
	"sort"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The coordinator and the indexer have to state the SAME rule about who may
// triage, and for one release they did not.
//
// internal/coordination admits a triage decision from the repository owner or
// from a signer holding the signed triager role, and from nobody else
// (coordination.triagerGrant). The registry admitted triage/* to admin,
// operator, and maintainer alone, and the signed triager role narrowed onto
// RoleDispatcher -- which none of those descriptors listed. The result was a
// contradiction in both directions at once:
//
//   - a triager was refused method_denied by the coordinator, so the role the
//     protocol invented for triage authorized no triage method;
//   - an administrator who was not also a triager passed the coordinator and
//     then had the decision it signed refused by every indexer.
//
// The only principal who satisfied both authorities was the repository owner.
//
// These tests pin the agreement rather than the fix, so a future edit that
// re-narrows either side has to argue with a named property.
func TestTheSignedTriagerRoleReachesEveryTriageMethod(t *testing.T) {
	roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleTriager})
	for _, method := range triageDecisionMethods() {
		if _, ok := allowedRole(roles, method); !ok {
			t.Errorf("a signer holding only the signed triager role is refused %s, "+
				"which is the one thing the role exists to authorize", method)
		}
	}
}

// A triager must also be able to accept, and acceptance converts through the
// ordinary signed task-creation path rather than through a triage-only side
// door. A triager that could decide but not create would be able to decline and
// snooze and nothing else.
func TestATriagerCanAlsoCreateTheTaskAcceptanceProduces(t *testing.T) {
	roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleTriager})
	if _, ok := allowedRole(roles, "task/create"); !ok {
		t.Fatal("a triager cannot create a task, so triage/accept could never complete")
	}
}

// A triager inherits task/assign authority from the RoleDispatcher coupling.
// This is intentional coupling, not accidental: a triager who can accept work
// must also be able to assign it, or the triage surface covers only half the
// lifecycle it authorises. See methods.go ServiceRolesForGrantRoles for the
// mapping that carries this.
func TestATriagerCanAlsoAssignTheTaskItAccepted(t *testing.T) {
	roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleTriager})
	if _, ok := allowedRole(roles, "task/assign"); !ok {
		t.Fatal("a triager cannot assign a task, so acceptance alone cannot place work")
	}
}

// The new service role confers triage and nothing else. Mapping the signed
// triager role onto an existing role would have handed triage to every agent
// that already dispatched work; this states that it did not.
func TestTheTriagerServiceRoleAuthorizesTriageAndNothingElse(t *testing.T) {
	reachable := []string{}
	for _, descriptor := range MethodDescriptors() {
		if _, ok := allowedRole([]Role{RoleTriager}, descriptor.Name); ok {
			reachable = append(reachable, descriptor.Name)
		}
	}
	sort.Strings(reachable)
	want := triageDecisionMethods()
	if len(reachable) != len(want) {
		t.Fatalf("RoleTriager reaches %v, want exactly %v", reachable, want)
	}
	for index := range want {
		if reachable[index] != want[index] {
			t.Fatalf("RoleTriager reaches %v, want exactly %v", reachable, want)
		}
	}
}

// A plain dispatcher must NOT gain triage from the fix. Widening RoleDispatcher
// instead of adding a role would have done exactly that, and would have handed
// "decide whose requests become work" to every agent that dispatches it.
func TestAPlainDispatcherStillCannotTriage(t *testing.T) {
	roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleDispatcher})
	for _, method := range triageDecisionMethods() {
		if _, ok := allowedRole(roles, method); ok {
			t.Errorf("a plain dispatcher was admitted to %s; triage is not dispatch", method)
		}
	}
}

// triageDecisionMethods is the sorted set the triager role is expected to
// reach: the five decisions, plus the two conversation links a triager makes
// while taking them.
func triageDecisionMethods() []string {
	methods := []string{
		"conversation/link", "conversation/unlink",
		"triage/accept", "triage/decline", "triage/merge", "triage/route", "triage/snooze",
	}
	sort.Strings(methods)
	return methods
}
