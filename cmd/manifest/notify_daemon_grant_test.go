package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type recordingNotificationGrantResolver struct {
	request  teampolicy.PermissionRequest
	decision teampolicy.PermissionDecision
}

func (r *recordingNotificationGrantResolver) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	r.request = request
	return r.decision, nil
}

func TestVerifyNotificationWorkerGrantPinsSignerIdentityMethodAndGrant(t *testing.T) {
	grant := strings.Repeat("a", 64)
	resolver := &recordingNotificationGrantResolver{decision: teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, GrantID: grant,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker}, WorkerIdentity: "fleet-notify-1",
	}}
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := verifyNotificationWorkerGrant(context.Background(), resolver, "repo", "signer", "fleet-notify-1", grant, now); err != nil {
		t.Fatal(err)
	}
	request := resolver.request
	if request.Repository != "repo" || request.Signer != "signer" || request.WorkerIdentity != "fleet-notify-1" ||
		request.GrantReference != grant || request.Method != "notification/deliver" ||
		request.Check != teampolicy.AuthorityCheckDispatchLive || request.CommandAt != now.Unix() {
		t.Fatalf("permission request = %#v", request)
	}
}

func TestVerifyNotificationWorkerGrantRefusesIncompleteAuthority(t *testing.T) {
	grant := strings.Repeat("a", 64)
	cases := map[string]teampolicy.PermissionDecision{
		"denied": {Resolution: indexstore.AuthorizationDenied, GrantID: grant,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker}, WorkerIdentity: "fleet-notify-1"},
		"another grant": {Resolution: indexstore.AuthorizationAllowed, GrantID: strings.Repeat("b", 64),
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker}, WorkerIdentity: "fleet-notify-1"},
		"broader role": {Resolution: indexstore.AuthorizationAllowed, GrantID: grant,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleAdmin}, WorkerIdentity: "fleet-notify-1"},
		"another identity": {Resolution: indexstore.AuthorizationAllowed, GrantID: grant,
			EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleNotificationWorker}, WorkerIdentity: "fleet-notify-2"},
	}
	for name, decision := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := &recordingNotificationGrantResolver{decision: decision}
			err := verifyNotificationWorkerGrant(context.Background(), resolver, "repo", "signer", "fleet-notify-1", grant, time.Now())
			if err == nil || !strings.Contains(err.Error(), "is not authorized by grant") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
