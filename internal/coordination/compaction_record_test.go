package coordination

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// A compaction record is owner-only, on exactly the terms the retention policy
// is and for one reason more.
//
// The policy says which history MAY eventually be deleted; the record says which
// history WAS. Every reader excludes an accepted record's events from its folds,
// so a delegated administrator who could publish one could make events vanish
// from every projection without holding a key that can delete a single byte --
// the same harm as deletion, with none of its evidence.
func TestCompactionRecordIsOwnerOnly(t *testing.T) {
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
	record := protocol.CompactionRecordV1{
		Schema: protocol.SchemaCompactionRecordV1, Repository: repository,
		RetentionPolicyEventID: strings.Repeat("a", 64),
		BasisCheckpoints:       []string{strings.Repeat("b", 64)},
		PrunedEvents:           []string{strings.Repeat("c", 64)},
		ProjectionDigest:       strings.Repeat("d", 64),
		CompactedAt:            1_700_000_000,
	}
	operation, err := protocol.BuildCompactionRecordOperation(record,
		fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, ownerHex, coordinate), policyEvent.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}

	ownerResult, err := authorizer.DecideCompactionRecord(context.Background(),
		indexer.AuthorizedEvent{PubKey: ownerHex, Repository: repository}, operation, record)
	if err != nil {
		t.Fatalf("owner decision: %v", err)
	}
	if ownerResult.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("owner result=%+v, want allowed", ownerResult)
	}

	adminResult, err := authorizer.DecideCompactionRecord(context.Background(),
		indexer.AuthorizedEvent{PubKey: admin.Public().Hex(), Repository: repository}, operation, record)
	if err != nil {
		t.Fatalf("admin decision: %v", err)
	}
	if adminResult.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("admin result=%+v, want denied: recording a deletion must not be delegable", adminResult)
	}
	// Denied, not unresolved: a decided no and missing evidence must stay
	// distinguishable, or a reader cannot tell refusal from ignorance.
	if adminResult.Decision.Reason == "" {
		t.Fatal("the denial states no reason")
	}
}
