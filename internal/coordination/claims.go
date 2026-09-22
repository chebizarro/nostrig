package coordination

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ClaimGrant is the durable coordination fact extracted from an exact replay
// basis. The task identity is carried by the enclosing kind-1900 operation.
type ClaimGrant struct {
	EventID        string    `json:"event_id"`
	TaskID         string    `json:"task_id"`
	Worker         string    `json:"worker"`
	LeaseID        string    `json:"lease_id"`
	ExpiresAt      time.Time `json:"expires_at"`
	RequestEventID string    `json:"request_event_id"`
	Frontier       []string  `json:"frontier"`
	CreatedAt      time.Time `json:"created_at"`
	Soft           bool      `json:"soft,omitempty"`
}

// ActiveAt implements the strict lease boundary: a grant is active only while
// now is earlier than expires_at.
func (g ClaimGrant) ActiveAt(now time.Time) bool {
	return !g.ExpiresAt.IsZero() && now.Before(g.ExpiresAt)
}

// EventualClaimRequest is a non-authoritative request candidate. ExpiresAt is
// derived by the coordinator from the pinned policy lease duration.
type EventualClaimRequest struct {
	EventID   string    `json:"event_id"`
	TaskID    string    `json:"task_id"`
	Worker    string    `json:"worker"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Released  bool      `json:"released,omitempty"`
}

// DeterministicLeaseID binds a lease to the exact policy, repository, task,
// worker, and request event. NUL separators make the preimage unambiguous.
//
// The lease ID is a deterministically-derived IDENTIFIER, not a secret or
// capability: every input is public projection data, so any observer who can
// read the event stream can compute any live lease ID. Callers MUST NOT gate
// access on possession of a lease ID alone. The lease ID is a freshness check
// ("is this the current lease?") and MUST be paired with an identity check
// (worker match or epoch-authority match) before granting access.
func DeterministicLeaseID(policyEventID, repository, taskID, worker, requestEventID string) (string, error) {
	values := []string{policyEventID, repository, taskID, worker, requestEventID}
	for index, value := range values {
		if strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("lease identity component %d is required", index)
		}
	}
	for _, eventID := range []string{policyEventID, requestEventID} {
		if len(eventID) != 64 || eventID != strings.ToLower(eventID) {
			return "", fmt.Errorf("lease event IDs must be lowercase 32-byte hex")
		}
		if _, err := hex.DecodeString(eventID); err != nil {
			return "", fmt.Errorf("lease event IDs must be lowercase 32-byte hex")
		}
	}
	digest := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return hex.EncodeToString(digest[:]), nil
}

// CurrentClaimGrant returns the grant that established the exact snapshot's
// current assignee. Expiration is reported, not silently folded into state, so
// the coordinator can prepend an explicit causal release before regranting.
func CurrentClaimGrant(basis materializer.ReplayBasis, snapshot protocol.TaskStateV3) (ClaimGrant, bool, error) {
	if snapshot.Assignee == "" || snapshot.ClaimedAt == nil {
		return ClaimGrant{}, false, nil
	}
	var winner ClaimGrant
	found := false
	for _, node := range basis.Nodes {
		operation := node.Context.Operation
		if operation.Op != protocol.OpClaimGrant || operation.TaskID != snapshot.ID || node.Context.CreatedAt != *snapshot.ClaimedAt {
			continue
		}
		var payload materializer.ClaimGrantPayload
		if err := json.Unmarshal(operation.Value, &payload); err != nil {
			return ClaimGrant{}, false, fmt.Errorf("decode applied claim grant %s: %w", node.Context.EventID, err)
		}
		if payload.Worker != snapshot.Assignee {
			continue
		}
		candidate := ClaimGrant{
			EventID: node.Context.EventID, TaskID: operation.TaskID, Worker: payload.Worker,
			LeaseID: payload.LeaseID, ExpiresAt: time.Unix(payload.ExpiresAt, 0).UTC(),
			RequestEventID: payload.RequestEventID, Frontier: append([]string(nil), payload.Frontier...),
			CreatedAt: time.Unix(node.Context.CreatedAt, 0).UTC(), Soft: payload.Soft,
		}
		// Deliberately NOT the NIP-01 replaceable tie-break: claim grants are an
		// append-only log, not mutually replaceable entity revisions, so an
		// equal-created_at tie breaks on the HIGHEST event id. Self-consistent by
		// design; do not "fix" it to lowest-id.
		if !found || candidate.CreatedAt.After(winner.CreatedAt) ||
			(candidate.CreatedAt.Equal(winner.CreatedAt) && candidate.EventID > winner.EventID) {
			winner, found = candidate, true
		}
	}
	return winner, found, nil
}

// EventualRequestsFromReplay returns applied claim requests with deterministic
// policy-derived expiration. The result is ordered by (created_at,event_id).
func EventualRequestsFromReplay(basis materializer.ReplayBasis, leaseDuration time.Duration) ([]EventualClaimRequest, error) {
	if leaseDuration <= 0 {
		return nil, fmt.Errorf("eventual request lease duration must be positive")
	}
	requests := make([]EventualClaimRequest, 0)
	for _, node := range basis.Nodes {
		operation := node.Context.Operation
		if operation.Op != protocol.OpClaimRequest {
			continue
		}
		var payload materializer.ClaimRequestPayload
		if err := json.Unmarshal(operation.Value, &payload); err != nil {
			return nil, fmt.Errorf("decode applied claim request %s: %w", node.Context.EventID, err)
		}
		createdAt := time.Unix(node.Context.CreatedAt, 0).UTC()
		requests = append(requests, EventualClaimRequest{
			EventID: node.Context.EventID, TaskID: operation.TaskID, Worker: payload.Worker,
			CreatedAt: createdAt, ExpiresAt: createdAt.Add(leaseDuration),
		})
	}
	sort.Slice(requests, func(i, j int) bool {
		if requests[i].CreatedAt.Equal(requests[j].CreatedAt) {
			return requests[i].EventID < requests[j].EventID
		}
		return requests[i].CreatedAt.Before(requests[j].CreatedAt)
	})
	return requests, nil
}

// SelectEventualWinner returns the greatest unexpired, unreleased request by
// (created_at,event_id). It is explicitly a candidate, never a confirmed claim.
func SelectEventualWinner(requests []EventualClaimRequest, now time.Time) (EventualClaimRequest, bool) {
	var winner EventualClaimRequest
	found := false
	for _, request := range requests {
		if request.Released || request.EventID == "" || request.Worker == "" || !now.Before(request.ExpiresAt) {
			continue
		}
		// Deliberately NOT the NIP-01 replaceable tie-break: eventual claim
		// requests are an append-only log, not mutually replaceable entity
		// revisions, so an equal-created_at tie breaks on the HIGHEST event id.
		// Self-consistent by design; do not "fix" it to lowest-id.
		if !found || request.CreatedAt.After(winner.CreatedAt) ||
			(request.CreatedAt.Equal(winner.CreatedAt) && request.EventID > winner.EventID) {
			winner, found = request, true
		}
	}
	return winner, found
}
