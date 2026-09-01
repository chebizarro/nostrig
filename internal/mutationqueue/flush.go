package mutationqueue

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The primitives in this file are local state transitions only. They own no
// relay transport and no index query semantics: a flush orchestrator publishes
// the stored bytes and consults the workspace index, then reports what happened
// here. Keeping the two apart is what lets the queue stay correct across a
// crash — every durable state change is a single atomic local commit that can
// be replayed from the exact signed request it describes.

// Publication is the local record of one publish attempt's outcome.
type Publication struct {
	At time.Time
	// AcceptedRelays is how many relays accepted the stored gift wrap.
	AcceptedRelays int
	// Ambiguous marks a partial or unconfirmed publication: some relay may
	// already hold the command, so the entry must never fall back to pending.
	Ambiguous bool
}

// BeginAttempt claims an entry for one flusher.
//
// A live lease held by a different attempt is refused; an expired lease is
// recovered and its attempt recorded as abandoned. Without this, two flushers
// could each decide to publish and then race to record contradictory outcomes
// for the same signed request.
func (s *Store) BeginAttempt(ctx context.Context, queueID string, expectedVersion uint64, lease AttemptLease) (Entry, error) {
	lease.AttemptID = strings.TrimSpace(lease.AttemptID)
	lease.Owner = strings.TrimSpace(lease.Owner)
	if lease.AttemptID == "" || lease.Owner == "" {
		return Entry{}, fmt.Errorf("%w: an attempt lease requires an attempt id and owner", ErrIntegrity)
	}
	if lease.AcquiredAt.IsZero() {
		lease.AcquiredAt = s.now()
	}
	lease.AcquiredAt = lease.AcquiredAt.UTC()
	if !lease.ExpiresAt.After(lease.AcquiredAt) {
		return Entry{}, fmt.Errorf("%w: an attempt lease must expire after it is acquired", ErrIntegrity)
	}
	lease.ExpiresAt = lease.ExpiresAt.UTC()

	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if entry.Lease != nil && entry.Lease.AttemptID != lease.AttemptID && !entry.Lease.Expired(lease.AcquiredAt) {
			return Entry{}, fmt.Errorf("%w: %s holds %s until %s",
				ErrLeased, entry.Lease.Owner, entry.QueueID, entry.Lease.ExpiresAt.Format(time.RFC3339))
		}
		if entry.Lease != nil && entry.Lease.AttemptID != lease.AttemptID {
			abandonAttempt(&entry, entry.Lease.AttemptID, lease.AcquiredAt)
		}
		if findAttempt(entry, lease.AttemptID) == nil {
			entry.Attempts = append(entry.Attempts, Attempt{
				AttemptID: lease.AttemptID,
				StartedAt: lease.AcquiredAt,
				Outcome:   AttemptInFlight,
			})
		}
		claim := lease
		entry.Lease = &claim
		return entry, nil
	})
}

// RecordPublication moves an entry out of pending once the stored gift wrap has
// been handed to at least one relay, or once publication became ambiguous.
//
// It never returns an entry to pending: after a relay may have accepted the
// command, only an authoritative answer can classify it.
func (s *Store) RecordPublication(ctx context.Context, queueID string, expectedVersion uint64,
	attemptID string, publication Publication) (Entry, error) {

	attemptID = strings.TrimSpace(attemptID)
	at := publication.At
	if at.IsZero() {
		at = s.now()
	}
	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if err := requireAttempt(entry, attemptID); err != nil {
			return Entry{}, err
		}
		if publication.AcceptedRelays <= 0 && !publication.Ambiguous {
			return Entry{}, fmt.Errorf("%w: a publication must be accepted or ambiguous", ErrIntegrity)
		}
		entry.State = StatePublished
		if attempt := findAttempt(entry, attemptID); attempt != nil {
			published := at.UTC()
			if published.Before(attempt.StartedAt) {
				published = attempt.StartedAt
			}
			attempt.Outcome = AttemptPublished
			attempt.PublishedAt = &published
			attempt.AcceptedRelays = publication.AcceptedRelays
			attempt.Ambiguous = publication.Ambiguous
		}
		return entry, nil
	})
}

// RecordAcknowledgement stores authoritative response metadata.
//
// The entry stays published, never materialized: an acknowledgement proves the
// coordinator accepted the command, not that this workspace can see the result.
func (s *Store) RecordAcknowledgement(ctx context.Context, queueID string, expectedVersion uint64,
	attemptID string, ack Acknowledgement) (Entry, error) {

	attemptID = strings.TrimSpace(attemptID)
	if ack.ReceivedAt.IsZero() {
		ack.ReceivedAt = s.now()
	}
	ack.ReceivedAt = ack.ReceivedAt.UTC()
	ack.ResponseEventID = strings.ToLower(strings.TrimSpace(ack.ResponseEventID))
	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if err := requireAttempt(entry, attemptID); err != nil {
			return Entry{}, err
		}
		acknowledgement := ack
		acknowledgement.EvidenceIDs = append([]string(nil), ack.EvidenceIDs...)
		entry.ACK = &acknowledgement
		entry.State = StatePublished
		completeAttempt(&entry, attemptID, AttemptAcknowledged, ack.ReceivedAt, nil)
		entry.Lease = nil
		return entry, nil
	})
}

// RecordConflict freezes an entry the coordinator refused on revision grounds.
func (s *Store) RecordConflict(ctx context.Context, queueID string, expectedVersion uint64,
	attemptID string, failure SafeError) (Entry, error) {

	return s.recordFailure(ctx, queueID, expectedVersion, attemptID, failure, StateConflicted, AttemptConflicted)
}

// RecordRejection freezes an entry the coordinator refused on policy or
// validation grounds.
func (s *Store) RecordRejection(ctx context.Context, queueID string, expectedVersion uint64,
	attemptID string, failure SafeError) (Entry, error) {

	return s.recordFailure(ctx, queueID, expectedVersion, attemptID, failure, StateRejected, AttemptRejected)
}

func (s *Store) recordFailure(ctx context.Context, queueID string, expectedVersion uint64, attemptID string,
	failure SafeError, state State, outcome AttemptOutcome) (Entry, error) {

	attemptID = strings.TrimSpace(attemptID)
	if failure.OccurredAt.IsZero() {
		failure.OccurredAt = s.now()
	}
	failure = NewSafeError(failure.Code, failure.Category, failure.Message, failure.OccurredAt)
	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if err := requireAttempt(entry, attemptID); err != nil {
			return Entry{}, err
		}
		recorded := failure
		entry.LastError = &recorded
		entry.State = state
		completeAttempt(&entry, attemptID, outcome, failure.OccurredAt, &recorded)
		entry.Lease = nil
		return entry, nil
	})
}

// RecordAttemptFailure releases a lease after a local failure that proves
// nothing about the authority — a signer mismatch, an unreachable relay, a
// cancelled run. The entry keeps its current state so a later attempt can
// republish exactly the same signed bytes.
func (s *Store) RecordAttemptFailure(ctx context.Context, queueID string, expectedVersion uint64,
	attemptID string, failure SafeError) (Entry, error) {

	attemptID = strings.TrimSpace(attemptID)
	if failure.OccurredAt.IsZero() {
		failure.OccurredAt = s.now()
	}
	failure = NewSafeError(failure.Code, failure.Category, failure.Message, failure.OccurredAt)
	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if err := requireAttempt(entry, attemptID); err != nil {
			return Entry{}, err
		}
		recorded := failure
		entry.LastError = &recorded
		completeAttempt(&entry, attemptID, AttemptFailed, failure.OccurredAt, &recorded)
		entry.Lease = nil
		return entry, nil
	})
}

// MarkMaterialized is the only path to the terminal state, and it demands local
// proof that covers everything the acknowledgement claimed. An entry whose
// evidence is incomplete stays published so an operator can still see that the
// result has not landed locally.
func (s *Store) MarkMaterialized(ctx context.Context, queueID string, expectedVersion uint64,
	evidence MaterializationEvidence) (Entry, error) {

	if evidence.At.IsZero() {
		evidence.At = s.now()
	}
	evidence.At = evidence.At.UTC()
	return s.Update(ctx, queueID, expectedVersion, func(entry Entry) (Entry, error) {
		if entry.ACK == nil {
			return Entry{}, fmt.Errorf("%w: %s has no acknowledgement to prove", ErrIncompleteEvidence, entry.QueueID)
		}
		if entry.ACK.Revision != "" && entry.ACK.Revision != evidence.Revision {
			return Entry{}, fmt.Errorf("%w: local evidence proves revision %q, not the acknowledged %q",
				ErrIncompleteEvidence, evidence.Revision, entry.ACK.Revision)
		}
		for _, id := range entry.ACK.EvidenceIDs {
			if !containsString(evidence.EvidenceIDs, id) {
				return Entry{}, fmt.Errorf("%w: acknowledged evidence %q is not present locally",
					ErrIncompleteEvidence, id)
			}
		}
		proof := evidence
		proof.EvidenceIDs = append([]string(nil), evidence.EvidenceIDs...)
		proof.IndexKeys = append([]string(nil), evidence.IndexKeys...)
		entry.Materialization = &proof
		entry.State = StateMaterialized
		entry.Lease = nil
		return entry, nil
	})
}

func findAttempt(entry Entry, attemptID string) *Attempt {
	for index := range entry.Attempts {
		if entry.Attempts[index].AttemptID == attemptID {
			return &entry.Attempts[index]
		}
	}
	return nil
}

func requireAttempt(entry Entry, attemptID string) error {
	if attemptID == "" {
		return fmt.Errorf("%w: an attempt id is required", ErrIntegrity)
	}
	if findAttempt(entry, attemptID) == nil {
		return fmt.Errorf("%w: entry %s has no attempt %q", ErrIntegrity, entry.QueueID, attemptID)
	}
	if entry.Lease != nil && entry.Lease.AttemptID != attemptID {
		return fmt.Errorf("%w: entry %s is leased by attempt %q", ErrLeased, entry.QueueID, entry.Lease.AttemptID)
	}
	return nil
}

func completeAttempt(entry *Entry, attemptID string, outcome AttemptOutcome, at time.Time, failure *SafeError) {
	attempt := findAttempt(*entry, attemptID)
	if attempt == nil {
		return
	}
	completed := at.UTC()
	if completed.Before(attempt.StartedAt) {
		completed = attempt.StartedAt
	}
	attempt.Outcome = outcome
	attempt.CompletedAt = &completed
	if failure != nil {
		recorded := *failure
		attempt.Error = &recorded
	}
}

func abandonAttempt(entry *Entry, attemptID string, at time.Time) {
	completeAttempt(entry, attemptID, AttemptAbandoned, at, nil)
}
