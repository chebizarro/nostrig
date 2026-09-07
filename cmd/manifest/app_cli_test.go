package main

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestAppCommandsMapToExactRegistryMethods(t *testing.T) {
	app := findCommand(t, "app")
	for _, name := range []string{"register", "update", "revoke", "install", "list", "show", "redirect-validate"} {
		if findSubcommand(app, name) == nil {
			t.Fatalf("app %s is missing", name)
		}
	}
	// The three mutating commands address three distinct registry methods. A
	// shared operation name would make the method scopes interchangeable.
	for operation, want := range map[string]string{
		"app-register": "app/register",
		"app-update":   "app/update",
		"app-revoke":   "app/revoke",
		// Installing is a NEW capability and gets its own method: a grant
		// scoped to grant/issue must not thereby admit introducing an outside
		// integration. Retiring an installation is the ordinary grant/revoke,
		// because revocation only ever narrows.
		"app-install": "app/install",
	} {
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok || method != want {
			t.Fatalf("%s resolves to %s ok=%v, want %s", operation, method, ok, want)
		}
	}
	// list, show, and redirect-validate are local projection reads, exactly as
	// `customer list` and `customer get` are: they publish nothing, so they
	// address no method. redirect-validate belongs here rather than above
	// because checking a callback URL against signed state is a read: the
	// browser install handshake derives its state token instead of having a
	// coordinator mint one, so there is no mutation for it to be scoped to.
	for _, operation := range []string{"app-list", "app-show", "app-get", "app-redirect-validate"} {
		if method, ok := taskfabric.MethodNameForCLIOperation(operation); ok {
			t.Fatalf("read command %s addresses mutation method %s", operation, method)
		}
	}
}

// Every parameter the app CLI emits must be declared by the method it is
// addressed to, and every parameter that method requires must be emitted —
// the same two-directional rule the bd surface is held to, for the same reason:
// both directions fail silently from the caller's side.
func TestAppCLIParametersMatchTheirMethodDescriptors(t *testing.T) {
	emissions := map[string]map[string]any{
		"app-register": {"repo_addr": "r", "app_event": "e"},
		"app-update":   {"repo_addr": "r", "app_event": "e", "expected_event_id": "x"},
		"app-revoke":   {"repo_addr": "r", "app_event": "e", "expected_event_id": "x"},
		"app-install":  {"repo_addr": "r", "team": "t", "security_event": "e", "challenge_event": "c"},
	}
	descriptors := map[string]taskfabric.MethodDescriptor{}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		descriptors[descriptor.Name] = descriptor
	}
	for operation, params := range emissions {
		method, ok := taskfabric.MethodNameForCLIOperation(operation)
		if !ok {
			t.Fatalf("operation %q is not registered", operation)
		}
		descriptor := descriptors[method]
		declared := map[string]struct{}{}
		for _, name := range append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...) {
			declared[name] = struct{}{}
		}
		for name := range params {
			if _, ok := declared[name]; !ok {
				t.Errorf("%s emits %q, which %s does not declare", operation, name, method)
			}
		}
		for _, name := range descriptor.Parameters.Required {
			if _, ok := params[name]; !ok {
				t.Errorf("%s requires %q, which %s does not emit", method, name, operation)
			}
		}
	}
}

// The rendered row names the state, the scope profiles, and the homepage,
// because those are the three facts a reviewer needs before installing.
func TestAppTextRowNamesStateProfilesAndHomepage(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	coordinate, err := protocol.AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.AppRegistrationV1{
		AppCoordinate: coordinate, Name: "Helpdesk Bridge",
		HomepageURL:   "https://apps.example.com/helpdesk",
		ScopeProfiles: []protocol.AppScopeProfile{protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead},
	}
	row := appTextRow(payload, strings.Repeat("e", 64), "complete")
	for _, want := range []string{coordinate, "active", "Helpdesk Bridge", "https://apps.example.com/helpdesk", "comment:write,task:read", "complete"} {
		if !strings.Contains(row, want) {
			t.Fatalf("row %q omits %q", row, want)
		}
	}
	at := int64(1700000000)
	payload.RevokedAt = &at
	if !strings.Contains(appTextRow(payload, "", ""), "revoked") {
		t.Fatal("a tombstone did not render as revoked")
	}
}

// Installing is a grant, so it must not acquire a second uninstall surface:
// retiring an installation is the ordinary grant/revoke, and a refresh token
// would be a second credential with its own lifetime and its own way of
// outliving the grant it was minted from.
func TestAppSurfaceHasNoUninstallOrRefreshCommand(t *testing.T) {
	app := findCommand(t, "app")
	for _, absent := range []string{"uninstall", "refresh", "rotate", "token"} {
		if findSubcommand(app, absent) != nil {
			t.Fatalf("app %s exists; rotation is revoke plus install and nothing else", absent)
		}
	}
	for _, operation := range []string{"app-uninstall", "app-refresh", "app-rotate"} {
		if method, ok := taskfabric.MethodNameForCLIOperation(operation); ok {
			t.Fatalf("operation %s addresses method %s", operation, method)
		}
	}
	// grant/revoke is the retirement path and it is registered.
	if method, ok := taskfabric.MethodNameForCLIOperation("grant-revoke"); !ok || method != "grant/revoke" {
		t.Fatalf("grant-revoke resolves to %s ok=%v", method, ok)
	}
}
