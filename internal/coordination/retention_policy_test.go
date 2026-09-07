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

// A retention policy is the only authority under which retained signed history
// may be deleted, so it must be publishable by the repository owner and by
// nobody else.
//
// A delegated administrator who could publish one could authorize deleting the
// evidence of their own actions, which is exactly the capability an audit trail
// exists to deny. There is deliberately no administrative grant path, and the
// absence is what this test holds.
func TestRetentionPolicyIsOwnerOnly(t *testing.T) {
	owner := gonostr.Generate()
	admin := gonostr.Generate()
	ownerHex := owner.Public().Hex()
	repository := nip34.RepoAddress(ownerHex, "retention")

	policyEvent := signedPolicyEvent(t, owner, repository, 100, coordinatedPolicy(ownerHex))
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://a": {policyEvent}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://a"}, CurrentTTL: time.Minute})
	authorizer := NewIndexerAuthorizer(loader)

	coordinate, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
		Policy:        fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, ownerHex, coordinate),
		PolicyEventID: policyEvent.ID.Hex(),
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 90},
		},
	}

	ownerResult, err := authorizer.DecideRetentionPolicy(context.Background(),
		indexer.AuthorizedEvent{PubKey: ownerHex, Repository: repository}, payload)
	if err != nil {
		t.Fatalf("owner decision: %v", err)
	}
	if ownerResult.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner result=%+v, want allowed", ownerResult)
	}

	adminResult, err := authorizer.DecideRetentionPolicy(context.Background(),
		indexer.AuthorizedEvent{PubKey: admin.Public().Hex(), Repository: repository}, payload)
	if err != nil {
		t.Fatalf("admin decision: %v", err)
	}
	if adminResult.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("admin result=%+v, want denied: history deletion must not be delegable", adminResult)
	}
	// Denied, not unresolved: a decided no and missing evidence must stay
	// distinguishable.
	if adminResult.Decision.Reason == "" {
		t.Fatal("the denial states no reason")
	}
}

// A window shorter than the floor, or a family this build does not know how to
// supersede with a checkpoint, must not be expressible.
//
// The floor exists because a leaked owner key must not be able to publish a
// policy that authorizes erasing everything on the next compaction; the closed
// family vocabulary exists because a window naming a family no enforcer
// recognises would read as protection while granting none.
func TestRetentionPolicyRefusesUnsafeWindows(t *testing.T) {
	repository := nip34.RepoAddress("aa"+repeatChar('b', 62), "retention")
	coordinate, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		t.Fatal(err)
	}
	base := protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
		Policy:        fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, owner, coordinate),
		PolicyEventID: repeatChar('c', 64),
	}
	for name, windows := range map[string][]protocol.RetentionWindowV1{
		"a zero window": {{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 0}},
		"a window below the floor": {
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: protocol.MinRetentionDays - 1},
		},
		"an unknown family": {{Family: "everything", RetainDays: 90}},
		"a repeated family": {
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 90},
			{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 120},
		},
	} {
		candidate := base
		candidate.Windows = windows
		if _, err := protocol.CanonicalRetentionPolicyV1(candidate); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}

	// And the safe one is accepted, so the refusals above are not vacuous.
	candidate := base
	candidate.Windows = []protocol.RetentionWindowV1{
		{Family: protocol.RetentionFamilyTaskOperation, RetainDays: protocol.MinRetentionDays},
	}
	if _, err := protocol.CanonicalRetentionPolicyV1(candidate); err != nil {
		t.Fatalf("a policy at the floor was refused: %v", err)
	}
}

func repeatChar(c byte, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = c
	}
	return string(out)
}
