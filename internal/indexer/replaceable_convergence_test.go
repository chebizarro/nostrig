package indexer

import (
	"context"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// TestReplaceableConvergenceLiveVsRebuildSameSecond feeds two revisions of one
// replaceable entity that share a created_at through BOTH the live fold and a
// full-history rebuild and asserts they select the same NIP-01 winner (lowest
// event id on the tie) and produce the same projection digest.
//
// Before nostrig-1lnx the tree was green precisely because no fixture did this:
// the live fold used replaceableEntityWins (lowest id) while the rebuild
// hand-rolled an ascending sort + last element (highest id), so a same-second
// pair resolved one way live and the other on rebuild -- a divergent
// ProjectionDigest and, on a generation swap, a silently flipped authorization
// outcome. The durable floor comparisons had the same inversion and could reject
// the NIP-01 winner as ReasonPolicyBelowFloor and wedge the repository.
//
// This test fails if ANY single site involved is reverted to highest-id-on-tie:
//   - processPolicy live fold (replaceableEntityWins)
//   - rebuildPolicyProjections winner selection
//   - policyFloorAllows (indexer) / sqlcore floorAtOrAbove (the durable floor)
//
// It ingests the higher-id revision FIRST so the floor is pinned to it, then the
// lower-id (NIP-01) winner: with the old highest-id floor ratchet the second
// ingest is rejected below floor and never becomes current.
func TestReplaceableConvergenceLiveVsRebuildSameSecond(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	idx, store := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()

	var owner gonostr.SecretKey
	owner[31] = 71
	var authorityA gonostr.SecretKey
	authorityA[31] = 72
	var authorityB gonostr.SecretKey
	authorityB[31] = 73
	repository := "30617:" + owner.Public().Hex() + ":manifest"

	// Two revisions of the same entity ("current"), same created_at, different
	// content (different coordination authority) so they have distinct event ids.
	const sameSecond = int64(10)
	revA := signedRepositoryPolicyEvent(t, repository, owner, sameSecond, authorityA.Public().Hex())
	revB := signedRepositoryPolicyEvent(t, repository, owner, sameSecond, authorityB.Public().Hex())
	if revA.ID.Hex() == revB.ID.Hex() {
		t.Fatal("test setup: the two revisions must have distinct event ids")
	}

	// NIP-01 keeps the LOWEST event id on an equal created_at.
	lower, higher := revA, revB
	if higher.ID.Hex() < lower.ID.Hex() {
		lower, higher = revB, revA
	}
	wantWinner := lower.ID.Hex()

	// Ingest the higher-id revision first so the floor is pinned to it, then the
	// lower-id NIP-01 winner. Both must apply; the second exercises the floor
	// gate that the pre-fix highest-id ratchet would have wedged.
	first, err := idx.Ingest(ctx, policyEnvelope(t, higher))
	if err != nil || first.Status != IngestApplied {
		t.Fatalf("higher-id ingest: status=%s err=%v", first.Status, err)
	}
	second, err := idx.Ingest(ctx, policyEnvelope(t, lower))
	if err != nil || second.Status != IngestApplied {
		t.Fatalf("lower-id (NIP-01 winner) ingest: status=%s err=%v (a highest-id floor ratchet rejects it below floor)", second.Status, err)
	}

	liveProjection, found := readPolicyProjection(t, store, repository)
	if !found {
		t.Fatal("live projection missing after ingest")
	}
	if liveProjection.EventID != wantWinner {
		t.Fatalf("live winner = %s, want lowest-id revision %s (highest-id-on-tie regression)", liveProjection.EventID, wantWinner)
	}
	liveFloor, found := readPolicyFloor(t, store, repository)
	if !found || liveFloor.EventID != wantWinner {
		t.Fatalf("live floor = %+v found=%v, want event id %s (floor must track the NIP-01 winner)", liveFloor, found, wantWinner)
	}
	liveDigest := liveProjection.ProjectionDigest

	// Now rebuild from the same retained inputs and require identical resolution.
	result, err := idx.RebuildRepository(ctx, repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}

	rebuiltProjection, found := readPolicyProjection(t, store, repository)
	if !found {
		t.Fatal("rebuilt projection missing")
	}
	if rebuiltProjection.EventID != wantWinner {
		t.Fatalf("rebuild winner = %s, want lowest-id revision %s (rebuild diverged from live fold)", rebuiltProjection.EventID, wantWinner)
	}
	if rebuiltProjection.ProjectionDigest != liveDigest {
		t.Fatalf("projection digest diverged: live=%s rebuild=%s", liveDigest, rebuiltProjection.ProjectionDigest)
	}
	rebuiltFloor, found := readPolicyFloor(t, store, repository)
	if !found || rebuiltFloor.EventID != wantWinner {
		t.Fatalf("rebuilt floor = %+v found=%v, want event id %s", rebuiltFloor, found, wantWinner)
	}
}
