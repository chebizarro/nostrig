package taskfabric

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The registry and the gate have to state the SAME rule about who may deliver
// a notification, and for one release they did not.
//
// internal/coordination admits a delivery only from a signer whose grant chain
// carries the signed notification-worker role explicitly
// (coordination.notificationWorkerGrant) -- the role inherits from nothing, and
// an admin who is not also a notification worker is refused. The registry
// agreed: notification/deliver is the one descriptor that lists
// RoleNotificationWorker, and it lists nothing else. But allowedRole -- the
// ordered list that IS the service-surface gate -- omitted
// RoleNotificationWorker entirely, so the only role that descriptor accepted
// could never be selected.
//
// Nothing observably broke, because the in-process worker
// (notificationworker.SigningSubmitter) signs, wraps, and publishes the gift
// wrap straight through the outbox and is authorized on ingest by the
// coordinator. The casualty was the OUT-OF-PROCESS path: the registered
// notification/deliver method exists precisely so a worker that is not in this
// process can submit the same operation, and every such submission was refused
// method_denied by a gate that agreed it should be allowed.
//
// These tests pin the agreement rather than the fix.
func TestTheSignedNotificationWorkerRoleReachesItsOwnMethod(t *testing.T) {
	roles := ServiceRolesForGrantRoles([]protocol.GrantRole{protocol.GrantRoleNotificationWorker})
	role, ok := allowedRole(roles, "notification/deliver")
	if !ok {
		t.Fatal("a signer holding only the signed notification-worker role is refused " +
			"notification/deliver, which is the one thing the role exists to authorize")
	}
	if role != RoleNotificationWorker {
		t.Fatalf("notification/deliver resolved to role %q, want %q: the role inherits from "+
			"nothing, so no broader role may stand in for it", role, RoleNotificationWorker)
	}
}

// The notification-worker role must remain unable to reach anything else. It
// inherits from nothing in both directions: nobody may stand in for it, and it
// may stand in for nobody.
func TestTheNotificationWorkerRoleAuthorizesNothingElse(t *testing.T) {
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Name == "notification/deliver" {
			continue
		}
		if _, ok := allowedRole([]Role{RoleNotificationWorker}, descriptor.Name); ok {
			t.Errorf("the notification-worker role reaches %s; it authorizes exactly one "+
				"method and inherits nothing", descriptor.Name)
		}
	}
}

// The general property the omission violated: allowedRole's ordered list is the
// whole gate, so a role a descriptor names but that list omits is a permission
// the registry grants and the gate can never select. Any future role added to a
// descriptor and forgotten here fails this test rather than failing silently.
func TestEveryRoleADescriptorNamesIsReachableThroughTheGate(t *testing.T) {
	for _, descriptor := range MethodDescriptors() {
		for _, role := range descriptor.AllowedRoles {
			if _, ok := allowedRole([]Role{role}, descriptor.Name); !ok {
				t.Errorf("descriptor %s allows role %q, but allowedRole omits that role from "+
					"its ordered list, so no caller holding it can ever be admitted",
					descriptor.Name, role)
			}
		}
	}
}
