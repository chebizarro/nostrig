package indexer

import (
	"context"
	"fmt"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	internalnostr "github.com/chebizarro/nostrig/internal/nostr"
)

// HealthGatedSource withholds scans from relays whose breaker is open and
// records every scan's outcome in the shared per-relay state machine.
//
// It is a decorator rather than a change to BackfillStream because the gate is
// a policy about which relays to spend time on, and BackfillStream owns
// something else entirely: what a scan proved. Keeping them apart is what
// guarantees the gate cannot invent completeness -- a withheld scan returns the
// same unreachable-relay failure a refused connection returns, so the coverage
// row and the open gap it produces are the ones the index would have recorded
// anyway.
//
// Attach the health machine here or to the underlying nostr.Client, never to
// both: each attempt would then be observed twice and every breaker would trip
// at half its configured limit. The shipped wiring gates at this layer, because
// this is where a withheld attempt still produces a coverage row.
//
// FAILOVER IS A POLICY NAME, NEVER AN AUTHORITY CLAIM. Skipping relay A and
// reading relay B changes which sockets this process opens. It does not change
// what any principal signed, which events exist, how they are authorized, or
// what the materializer folds them into. A relay is a cache of signed events
// and nothing more; a pool with a different membership answers the same
// questions with different completeness, never with different facts.
type HealthGatedSource struct {
	Source RelaySource
	Health *internalnostr.PoolHealth
	// Now is injectable so a test can assert breaker timing without sleeping.
	Now func() time.Time
}

var _ RelaySource = HealthGatedSource{}

// Backfill gates one bounded scan.
func (s HealthGatedSource) Backfill(ctx context.Context, request BackfillRequest) (BackfillResult, error) {
	if s.Source == nil {
		return BackfillResult{}, fmt.Errorf("relay source is required")
	}
	s.Health.Track(request.Relay)
	if allowed, status := s.Health.Admit(request.Relay); !allowed {
		return withheldBackfill(request, status, s.now())
	}
	result, err := s.Source.Backfill(ctx, request)
	s.observe(request.Relay, result, err)
	return result, err
}

// Subscribe gates one live subscription on the same evidence.
func (s HealthGatedSource) Subscribe(ctx context.Context, request SubscribeRequest) (RelaySubscription, error) {
	if s.Source == nil {
		return nil, fmt.Errorf("relay source is required")
	}
	s.Health.Track(request.Relay)
	if allowed, status := s.Health.Admit(request.Relay); !allowed {
		return nil, &internalnostr.RelayUnreachableError{
			Relays: []string{request.Relay},
			Failures: []*internalnostr.RelayQueryFailure{{
				Relay: request.Relay, Stage: internalnostr.RelayStageConnect,
				Cause: breakerCause(status),
			}},
		}
	}
	subscription, err := s.Source.Subscribe(ctx, request)
	if err != nil {
		s.Health.Observe(request.Relay, internalnostr.OutcomeFailed,
			internalnostr.RelayReasonSubscribeRefused, err.Error())
	}
	return subscription, err
}

func (s HealthGatedSource) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// withheldBackfill returns the same shape a relay outage returns.
//
// It is deliberately not a distinct error class. A withheld scan and a refused
// connection leave the caller in exactly the same epistemic position -- this
// relay proved nothing about this filter -- and giving the breaker its own
// error would invite a caller to treat it as less serious than the outage it is
// standing in for. The status detail records that the process withheld it.
func withheldBackfill(request BackfillRequest, status internalnostr.RelayStatus, now time.Time) (BackfillResult, error) {
	failure := &internalnostr.RelayQueryFailure{
		Relay: request.Relay, Stage: internalnostr.RelayStageConnect, Cause: breakerCause(status),
	}
	err := &internalnostr.RelayUnreachableError{Relays: []string{request.Relay}, Failures: []*internalnostr.RelayQueryFailure{failure}}
	return BackfillResult{Session: RelaySessionResult{
		Relay: request.Relay, ScanGeneration: request.ScanGeneration,
		Truncated: false, Reason: indexstore.ReasonRelayUnreachable,
		Err: err, CompletedAt: now,
	}}, err
}

// breakerCause states the underlying failure, not the breaker's own name. "The
// breaker is open because the circuit is open" is a tautology an operator
// cannot act on; the detail carries the failure that tripped it.
func breakerCause(status internalnostr.RelayStatus) error {
	detail := status.Detail
	if detail == "" {
		detail = string(status.Reason)
	}
	return fmt.Errorf("relay attempt withheld until %s: %s",
		status.RetryAfter.UTC().Format(time.RFC3339Nano), detail)
}

// observe records what a completed scan established.
func (s HealthGatedSource) observe(relay string, result BackfillResult, err error) {
	switch {
	case err != nil:
		outcome, reason := scanOutcome(err, result)
		s.Health.Observe(relay, outcome, reason, err.Error())
	case result.Session.Truncated:
		s.Health.Observe(relay, internalnostr.OutcomePartial, internalnostr.RelayReasonTruncated,
			string(result.Session.Reason))
	default:
		s.Health.Observe(relay, internalnostr.OutcomeProven, internalnostr.RelayReasonProven, "")
	}
}

func scanOutcome(err error, result BackfillResult) (internalnostr.RelayOutcome, internalnostr.RelayReason) {
	reason, truncated := relayErrorReason(err)
	if truncated || result.Session.Truncated {
		return internalnostr.OutcomePartial, internalnostr.RelayReasonTruncated
	}
	return internalnostr.OutcomeFailed, HealthReasonForCoverage(reason)
}

// HealthReasonForCoverage maps a persisted coverage reason to the relay-health
// vocabulary.
//
// The two vocabularies are deliberately separate and this function is the only
// bridge. A coverage reason answers "what qualifies this recorded evidence",
// which is a durable fact about a filter digest that outlives every connection;
// a health reason answers "what is this host doing to us lately", which is a
// decaying opinion about a socket. Collapsing them would make a permanent gap
// in the index decay away with a breaker, or a recovered relay reopen a gap the
// evidence had already closed.
//
// The mapping is total over the coverage reasons a relay scan can produce, and
// TestHealthReasonMappingIsTotal holds it that way in both directions.
func HealthReasonForCoverage(reason indexstore.ReasonCode) internalnostr.RelayReason {
	switch reason {
	case indexstore.ReasonRelayUnreachable:
		return internalnostr.RelayReasonConnectRefused
	case indexstore.ReasonSubscriptionLost, indexstore.ReasonSubscriptionOverflow:
		return internalnostr.RelayReasonStreamLost
	case indexstore.ReasonPageLimit, indexstore.ReasonEventLimit,
		indexstore.ReasonTimestampBoundary, indexstore.ReasonLegacyFetcherLimit:
		return internalnostr.RelayReasonTruncated
	case indexstore.ReasonFilterChanged:
		return internalnostr.RelayReasonClosedByRelay
	default:
		return internalnostr.RelayReasonStreamLost
	}
}

// ScanCoverageReasons is the closed set of coverage reasons a relay scan can
// produce. It exists so the mapping rule test asserts over the real set rather
// than over whatever the test author remembered.
func ScanCoverageReasons() []indexstore.ReasonCode {
	return []indexstore.ReasonCode{
		indexstore.ReasonRelayUnreachable, indexstore.ReasonSubscriptionLost,
		indexstore.ReasonSubscriptionOverflow, indexstore.ReasonPageLimit,
		indexstore.ReasonEventLimit, indexstore.ReasonTimestampBoundary,
		indexstore.ReasonLegacyFetcherLimit, indexstore.ReasonFilterChanged,
	}
}
