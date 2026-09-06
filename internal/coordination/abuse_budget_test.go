package coordination

import (
	"context"
	"fmt"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The abuse budget is owner-only, and stays owner-only.
//
// A delegated administrator holds the roles that would let them publish an SLA
// policy or a routing table. They must not be able to publish a ceiling that
// bounds the operations they themselves run: a limit its subjects can raise is
// not a limit. This asserts the ABSENCE of a grant path, which is the kind of
// property that quietly grows one later.
func TestAbuseBudgetIsOwnerOnly(t *testing.T) {
	owner := gonostr.Generate()
	admin := gonostr.Generate()
	ownerHex := owner.Public().Hex()
	repository := nip34.RepoAddress(ownerHex, "budget")

	policyEvent := signedPolicyEvent(t, owner, repository, 100, coordinatedPolicy(ownerHex))
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://a": {policyEvent}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://a"}, CurrentTTL: time.Minute})
	authorizer := NewIndexerAuthorizer(loader)

	coordinate, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.AbuseBudgetV1{
		Schema: protocol.SchemaAbuseBudgetV1, Repository: repository,
		Policy:        fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, ownerHex, coordinate),
		PolicyEventID: policyEvent.ID.Hex(),
		Limits: []protocol.AbuseBudgetLimitV1{
			{Operation: protocol.AbuseOpIndexRebuild, PerHour: 10, Burst: 2},
		},
	}

	ownerResult, err := authorizer.DecideAbuseBudget(context.Background(),
		indexer.AuthorizedEvent{PubKey: ownerHex, Repository: repository}, payload)
	if err != nil {
		t.Fatalf("owner decision: %v", err)
	}
	if ownerResult.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner result=%+v, want allowed", ownerResult)
	}

	adminResult, err := authorizer.DecideAbuseBudget(context.Background(),
		indexer.AuthorizedEvent{PubKey: admin.Public().Hex(), Repository: repository}, payload)
	if err != nil {
		t.Fatalf("admin decision: %v", err)
	}
	if adminResult.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("admin result=%+v, want denied: the budget must not be raisable by its subjects", adminResult)
	}
	// Denied, not unresolved: this is a decided no, not missing evidence, and
	// the two must stay distinguishable.
	if adminResult.Decision.Reason == "" {
		t.Fatal("the denial states no reason")
	}
}
