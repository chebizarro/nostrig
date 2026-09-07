package coordination

import (
	"context"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// signedLongAgo is an instant far outside any skew window. Every event in this
// file carries it, because the whole question is what the indexer does with an
// event it did not witness being signed.
const signedLongAgo = int64(1_700_000_000)

func historicalEvent(signer, repository string) indexer.AuthorizedEvent {
	return indexer.AuthorizedEvent{PubKey: signer, Repository: repository, CreatedAt: signedLongAgo}
}

// TestIngestAsksTheHistoricalQuestionAtTheEventsOwnInstant is nostrig-sx5v at
// the seam that had the bug.
//
// The indexer authorizer folds signed events that already happened. It must ask
// whether the signer was authorized when it signed -- naming the event's own
// created_at and the historical check -- rather than whether it may act now.
// Asking the live question here is what made a repository older than five
// minutes unreadable to a fresh reader.
func TestIngestAsksTheHistoricalQuestionAtTheEventsOwnInstant(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	allowed := teampolicy.PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, RootPrincipal: c.principal,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTriager},
	}

	t.Run("cycle", func(t *testing.T) {
		permissions := &fakeCyclePermissions{decision: allowed}
		authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
			WithCyclePermissionResolver(permissions)
		if _, err := authorizer.DecideCycle(ctx,
			historicalEvent(c.principal, c.resolved.Repository),
			c.cyclePayload(t, c.team, c.principal)); err != nil {
			t.Fatal(err)
		}
		assertHistoricalIngest(t, permissions.request)
	})

	t.Run("saved view", func(t *testing.T) {
		permissions := &fakeViewPermissions{decision: allowed}
		authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
			WithViewPermissionResolver(permissions)
		if _, err := authorizer.DecideSavedView(ctx,
			historicalEvent(c.principal, c.resolved.Repository),
			c.savedViewPayload(t, protocol.ViewScopeTeam, c.team, c.principal)); err != nil {
			t.Fatal(err)
		}
		assertHistoricalIngest(t, permissions.request)
	})
}

// TestTheOwnerShortcutIsUnchangedByTheHistoricalDistinction is the
// no-regression assertion at this seam: an owner-signed historical event was
// admitted before the split and is admitted after it, without the resolver
// being consulted at all. The owner is the identity the policy every grant
// hangs from is signed by, and that has not moved.
func TestTheOwnerShortcutIsUnchangedByTheHistoricalDistinction(t *testing.T) {
	ctx := context.Background()
	c := newTeamPolicyContext(t)
	permissions := &fakeCyclePermissions{
		decision: teampolicy.PermissionDecision{
			Resolution: indexstore.AuthorizationDenied, Reason: indexstore.ReasonClockSkew,
		},
	}
	authorizer := NewIndexerAuthorizer(&fakePolicyResolver{resolved: c.resolved}).
		WithCyclePermissionResolver(permissions)

	result, err := authorizer.DecideCycle(ctx,
		historicalEvent(c.owner, c.resolved.Repository),
		c.cyclePayload(t, "", c.owner))
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("an owner-signed historical event was refused: result=%#v err=%v", result, err)
	}
	if permissions.request.Signer != "" {
		t.Fatalf("the owner shortcut consulted the grant resolver: %#v", permissions.request)
	}
}

func assertHistoricalIngest(t *testing.T, request teampolicy.PermissionRequest) {
	t.Helper()
	if request.Check != teampolicy.AuthorityCheckIngestHistorical {
		t.Fatalf("ingest asked %q; folding a signed event is a historical question", request.Check)
	}
	if request.CommandAt != signedLongAgo {
		t.Fatalf("ingest resolved at %d; it must resolve at the event's own instant %d",
			request.CommandAt, signedLongAgo)
	}
}
