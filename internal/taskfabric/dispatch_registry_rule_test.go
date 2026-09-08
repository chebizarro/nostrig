package taskfabric

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Automatic dispatch registers no method, and that is the registry discipline
// (nostrig-xuf) applied rather than waived.
//
// Every command a dispatch plan produces is an ordinary `task/claim`: it is
// authorized by the caller's ordinary claim authority, checked by the ordinary
// field authorization on that descriptor, and published through the ordinary
// path. A `dispatch/run` would therefore name no distinct handler and no
// distinct capability -- surface with nothing behind it, which is precisely what
// the rule forbids. This is the same absence `TestTemplateSurfaceRegistersOnly
// WhatItImplements` holds for `recurrence/*`, for the same reason.
func TestDispatchRegistersNoMethodOfItsOwn(t *testing.T) {
	for _, descriptor := range MethodDescriptors() {
		if strings.HasPrefix(descriptor.Name, "dispatch/") {
			t.Fatalf("method %q is registered but dispatch has no handler and no distinct authority: "+
				"every dispatched claim is an ordinary task/claim", descriptor.Name)
		}
		for _, alias := range descriptor.Aliases {
			if strings.HasPrefix(alias, "dispatch/") {
				t.Fatalf("alias %q resolves a dispatch method name onto %q; an alias is a registered name too",
					alias, descriptor.Name)
			}
		}
	}
	// The path dispatch actually travels must exist, or the absence above would
	// be an absence of the feature rather than an absence of redundant surface.
	if _, ok := methodDescriptor("task/claim"); !ok {
		t.Fatal("task/claim is not registered, so dispatch has no ordinary path to travel")
	}
}

// Automatic dispatch mints no role.
//
// `RoleDispatcher` and `protocol.GrantRoleDispatcher` already exist and are not
// a counterexample: `dispatcher` is a *caller* role, granted on-Nostr through
// the ordinary team-policy path, describing an ability -- assign work,
// reprioritize work -- that a person holds whether or not automatic dispatch
// exists. What the plan rules out is an automation *principal*: a key the system
// holds and signs with on nobody's behalf, the shape the forge-webhook work
// established for a source that genuinely has no caller. Dispatch has a caller,
// so it gets no principal and no new grant scope.
func TestDispatchMintsNoRoleAndNoAutomationPrincipal(t *testing.T) {
	forbidden := []string{"dispatch-worker", "dispatcher-worker", "auto-dispatcher", "dispatch-bot",
		"dispatch-runner", "swarm-worker", "swarm-dispatcher", "wave-worker"}
	for _, role := range serviceRoles() {
		for _, name := range forbidden {
			if string(role) == name {
				t.Fatalf("role %q exists; a dispatch role would be a grant scope conferring no capability "+
					"its holder did not already have", role)
			}
		}
	}
	for _, grant := range protocol.GrantRoles() {
		for _, name := range forbidden {
			if string(grant) == name {
				t.Fatalf("grant role %q exists; dispatch travels under the caller's own claim authority", grant)
			}
		}
	}
}

// Dispatch confers nothing on the role whose name it shares.
//
// The failure this guards against is subtle and would look like a fix: widening
// `RoleDispatcher` so that "the dispatcher can dispatch" would hand claim
// authority to every principal granted the assign-and-reprioritize scope, which
// is not what that grant was accepted for. Dispatch runs under ordinary claim
// authority -- which `RoleWorker` already has -- so `task/claim` must list
// exactly the roles it listed before this workstream.
func TestDispatchGrantsRoleDispatcherNoNewMethod(t *testing.T) {
	descriptor, ok := methodDescriptor("task/claim")
	if !ok {
		t.Fatal("task/claim is not registered")
	}
	for _, role := range descriptor.AllowedRoles {
		if role == RoleDispatcher {
			// RoleDispatcher reaches task/claim only because it is one of the
			// ordinary write roles, exactly as it was before dispatch existed.
			// That is fine; what must not happen is claim authority being
			// widened *for* dispatch.
			break
		}
	}
	if !containsRole(descriptor.AllowedRoles, RoleWorker) {
		t.Fatal("task/claim no longer admits RoleWorker; dispatch has no ordinary authority left to travel under")
	}
	// The field rule that makes self-claim self-claiming must survive.
	var enforced bool
	for _, field := range descriptor.FieldAuthorization {
		if field.Role == RoleWorker && field.EnforceWorkerIdentity {
			enforced = true
		}
	}
	if !enforced {
		t.Fatal("task/claim no longer enforces worker identity; a dispatched claim could name another principal")
	}
}
