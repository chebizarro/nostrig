package coordination

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestDeterministicLeaseIDBindsEveryComponent(t *testing.T) {
	policyID, requestID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	first, err := DeterministicLeaseID(policyID, "30617:owner:repo", "task", "worker", requestID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := DeterministicLeaseID(policyID, "30617:owner:repo", "task", "worker", requestID)
	if err != nil || first != second || len(first) != 64 {
		t.Fatalf("deterministic lease = %q, %q, %v", first, second, err)
	}
	changed, err := DeterministicLeaseID(policyID, "30617:owner:repo", "task", "other", requestID)
	if err != nil || changed == first {
		t.Fatalf("worker was not bound into lease ID: %q, %v", changed, err)
	}
}

func TestClaimGrantLeaseBoundaries(t *testing.T) {
	expiresAt := time.Unix(100, 0).UTC()
	grant := ClaimGrant{ExpiresAt: expiresAt}
	if !grant.ActiveAt(expiresAt.Add(-time.Second)) {
		t.Fatal("grant was inactive before expiration")
	}
	if grant.ActiveAt(expiresAt) || grant.ActiveAt(expiresAt.Add(time.Second)) {
		t.Fatal("grant remained active at or after expiration")
	}
}

func TestCurrentClaimGrantMatchesExactSnapshotWinner(t *testing.T) {
	claimedAt := int64(20)
	requestID := strings.Repeat("1", 64)
	grantID := strings.Repeat("2", 64)
	payload, _ := json.Marshal(materializer.ClaimGrantPayload{
		Worker: "worker", LeaseID: "lease", ExpiresAt: 100,
		RequestEventID: requestID, Frontier: []string{requestID},
	})
	basis := materializer.ReplayBasis{Nodes: []materializer.ReplayNode{{Context: materializer.OperationContext{
		EventID: grantID, CreatedAt: claimedAt,
		Operation: protocol.Operation{Op: protocol.OpClaimGrant, TaskID: "task", Value: payload},
	}}}}
	grant, found, err := CurrentClaimGrant(basis, protocol.TaskStateV3{ID: "task", Assignee: "worker", ClaimedAt: &claimedAt})
	if err != nil || !found || grant.EventID != grantID || grant.Worker != "worker" || grant.LeaseID != "lease" {
		t.Fatalf("current grant = %#v, %v, %v", grant, found, err)
	}
	if _, found, err := CurrentClaimGrant(basis, protocol.TaskStateV3{ID: "task"}); err != nil || found {
		t.Fatalf("unassigned task reported a grant: found=%v err=%v", found, err)
	}
}

func TestEventualWinnerIsDeterministicAndUnsafe(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	requests := []EventualClaimRequest{
		{EventID: strings.Repeat("1", 64), Worker: "old", CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Minute)},
		{EventID: strings.Repeat("2", 64), Worker: "tie-low", CreatedAt: now, ExpiresAt: now.Add(time.Minute)},
		{EventID: strings.Repeat("3", 64), Worker: "tie-high", CreatedAt: now, ExpiresAt: now.Add(time.Minute)},
		{EventID: strings.Repeat("4", 64), Worker: "expired", CreatedAt: now.Add(time.Second), ExpiresAt: now},
		{EventID: strings.Repeat("5", 64), Worker: "released", CreatedAt: now.Add(2 * time.Second), ExpiresAt: now.Add(time.Minute), Released: true},
	}
	winner, found := SelectEventualWinner(requests, now)
	if !found || winner.Worker != "tie-high" || winner.EventID != strings.Repeat("3", 64) {
		t.Fatalf("eventual winner = %#v, %v", winner, found)
	}
	for i, j := 0, len(requests)-1; i < j; i, j = i+1, j-1 {
		requests[i], requests[j] = requests[j], requests[i]
	}
	again, found := SelectEventualWinner(requests, now)
	if !found || again.EventID != winner.EventID {
		t.Fatalf("permutation winner = %#v, %v", again, found)
	}
}

func TestLeaseIDIsIdentifierNotCapability(t *testing.T) {
	// Lease ID is a deterministic hash of five public-projection values.
	// It must never be used as an authorization capability; any observer
	// with read access to the event stream can compute any live lease ID.
	// Authz gates MUST pair lease ID checks with worker/epoch-authority
	// identity verification (see claim_coordinator.go:266-276).
	policyID := strings.Repeat("a", 64)
	requestID := strings.Repeat("b", 64)

	// Any two callers with the same public inputs get the same lease ID.
	once, err := DeterministicLeaseID(policyID, "repo", "task", "worker", requestID)
	if err != nil || len(once) != 64 {
		t.Fatalf("lease ID from public data: %q, %v", once, err)
	}
	again, err := DeterministicLeaseID(policyID, "repo", "task", "worker", requestID)
	if err != nil || again != once {
		t.Fatalf("lease ID not deterministic: %q vs %q, %v", again, once, err)
	}

	// All inputs are public projection data, so any external observer with
	// the same event-stream view can compute the lease ID.
	observer := sha256.Sum256([]byte(strings.Join(
		[]string{policyID, "repo", "task", "worker", requestID}, "\x00")))
	expected := hex.EncodeToString(observer[:])
	if once != expected {
		t.Fatalf("lease ID does not match public derivation: %q != %q", once, expected)
	}
}

func TestEventualRequestsFromReplayUsesPolicyDuration(t *testing.T) {
	payload, _ := json.Marshal(materializer.ClaimRequestPayload{Worker: "worker"})
	basis := materializer.ReplayBasis{Nodes: []materializer.ReplayNode{{Context: materializer.OperationContext{
		EventID: strings.Repeat("a", 64), CreatedAt: 10,
		Operation: protocol.Operation{Op: protocol.OpClaimRequest, TaskID: "task", Value: payload},
	}}}}
	requests, err := EventualRequestsFromReplay(basis, 30*time.Second)
	if err != nil || len(requests) != 1 || !requests[0].ExpiresAt.Equal(time.Unix(40, 0).UTC()) {
		t.Fatalf("eventual requests = %#v, %v", requests, err)
	}
}
