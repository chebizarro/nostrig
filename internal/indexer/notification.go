package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// notificationPreferencesOwner serializes one principal's preference document.
type notificationPreferencesOwner struct{ mu sync.Mutex }

// inboxStateOwner serializes one bucket of one principal's inbox. The bucket is
// the unit rather than the whole inbox precisely because the state is sharded:
// making the owner the unit would reintroduce the contention the shape exists
// to remove.
type inboxStateOwner struct{ mu sync.Mutex }

// notificationDeliveryOwner serializes one notification -- one idempotency key
// for one recipient -- so two deliveries of it arriving at once coalesce rather
// than racing to create the item.
type notificationDeliveryOwner struct{ mu sync.Mutex }

// processNotificationPreferences projects one owner-signed preference revision.
//
// Like every other owner-keyed family the projection is a fold over the
// identity's retained revisions rather than an edit of one row, so a revision
// whose declared predecessor has not arrived is retained and left pending, and
// that predecessor's later arrival releases it with no special replay path.
func (i *Indexer) processNotificationPreferences(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.NotificationPreferencesV1, attempt uint64) (IngestResult, error) {
	decision := i.decideNotificationPreferences(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key := indexstore.NotificationPreferencesKey{Repository: payload.Repository, Owner: payload.Owner}
	if key.Repository != event.Repository || entity.Type != protocol.EntityNotificationPreferences {
		return IngestResult{}, errIntegrity("notification preferences identity disagrees with its entity")
	}
	if entity.Scope != key.Repository || entity.ID != protocol.NotificationPreferencesEntityID {
		return IngestResult{}, errIntegrity("notification preferences entity identity disagrees with its payload")
	}
	owner := i.notificationPreferencesOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
		Key: key, ProjectionGeneration: generation, Preferences: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.NotificationPreferencesRecord
	var existing indexstore.NotificationPreferencesRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListNotificationPreferencesRevisions(ctx, generation, indexstore.NotificationPreferencesQuery{
			Repository: key.Repository, Owner: key.Owner,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.NotificationPreferences(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldNotificationPreferencesLineage(dropNotificationPreferencesRevision(revisions, candidate.EventID), candidate)
	class, err := i.classifyIngest(ctx, generation, event, notificationPreferencesStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutNotificationPreferencesRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceNotificationPreferencesProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	if fold.hasWinner {
		projectionDigest = fold.winner.ProjectionDigest
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

type notificationPreferencesFold struct {
	winner    indexstore.NotificationPreferencesRecord
	hasWinner bool
	retained  []indexstore.NotificationPreferencesRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldNotificationPreferencesLineage reduces one principal's retained preference
// revisions.
//
// The canonical root prefers the owner's own signature over a delegate's,
// because the owner signing for themselves is the most direct evidence there
// is; among delegates the lowest author wins so every reader agrees. Losers are
// retained and marked rather than dropped: a caller holding the loser's event
// ID has to be able to learn it is not canonical, not that it never existed.
func foldNotificationPreferencesLineage(revisions []indexstore.NotificationPreferencesRecord, incoming indexstore.NotificationPreferencesRecord) notificationPreferencesFold {
	byEvent := map[string]indexstore.NotificationPreferencesRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.NotificationPreferencesRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	rootAuthor := canonicalOwnerRoot(len(ordered), func(index int) (string, string, bool) {
		revision := ordered[index]
		return revision.Author, revision.Key.Owner, revision.PreviousEventID == ""
	})

	fold := notificationPreferencesFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := notificationPreferencesEligibility(revision, byEvent, eligible, rootAuthor)
		qualified := revision
		switch reason {
		case "":
			eligible[revision.EventID] = true
			qualified.Completeness = indexstore.CompletenessComplete
			qualified.Reason = ""
		case indexstore.ReasonMissingParent:
			fold.pending[revision.EventID] = struct{}{}
			qualified.Completeness = indexstore.CompletenessPendingParents
			qualified.Reason = reason
		default:
			fold.rejected[revision.EventID] = reason
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = reason
		}
		canonical, err := indexstore.CanonicalNotificationPreferencesRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = revision.RowRevision
		fold.retained = append(fold.retained, canonical)
		if reason != "" {
			continue
		}
		if !fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, canonical.CreatedAt, canonical.EventID) {
			fold.winner, fold.hasWinner = canonical, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		// A revision waiting for its predecessor could still supersede the
		// current winner once that predecessor arrives, so the projection is
		// qualified rather than reported as settled.
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
		if requalified, err := indexstore.CanonicalNotificationPreferencesRecord(fold.winner); err == nil {
			requalified.RowRevision = fold.winner.RowRevision
			fold.winner = requalified
		}
	}
	sortNotificationPreferences(fold.retained)
	return fold
}

func notificationPreferencesEligibility(revision indexstore.NotificationPreferencesRecord, all map[string]indexstore.NotificationPreferencesRecord, eligible map[string]bool, rootAuthor string) indexstore.ReasonCode {
	if revision.PreviousEventID == "" {
		if rootAuthor != "" && revision.Author != rootAuthor {
			// Two roots are two principals claiming one addressable identity,
			// and only one can be the document every reader resolves to.
			return indexstore.ReasonNotificationPreferencesIdentityConflict
		}
		return ""
	}
	// A successor is judged by the revision it names, not by who signed it. One
	// principal legitimately writes from several devices, each with its own
	// delegated key: a laptop that could not extend a lineage its phone opened
	// would make multi-device use impossible. Authorization already proved the
	// signer resolves to this owner's root; the predecessor pointer decides the
	// rest.
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		// A successor cannot be more settled than the revision it replaces.
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		return indexstore.ReasonNotificationPreferencesSuccessionInvalid
	}
	if err := protocol.ValidateNotificationPreferencesSuccession(predecessor.Preferences, revision.Preferences); err != nil {
		return indexstore.ReasonNotificationPreferencesSuccessionInvalid
	}
	return ""
}

// notificationPreferencesStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func notificationPreferencesStanding(fold notificationPreferencesFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func notificationPreferencesDisposition(fold notificationPreferencesFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := notificationPreferencesStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// processInboxState projects one owner-signed inbox revision.
func (i *Indexer) processInboxState(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.InboxStateV1, attempt uint64) (IngestResult, error) {
	decision := i.decideInboxState(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key := indexstore.InboxStateKey{Repository: payload.Repository, Owner: payload.Owner, Bucket: payload.Bucket}
	if key.Repository != event.Repository || entity.Type != protocol.EntityInboxState {
		return IngestResult{}, errIntegrity("inbox state identity disagrees with its entity")
	}
	if entity.Scope != key.Repository || entity.ID != key.Bucket {
		return IngestResult{}, errIntegrity("inbox state entity identity disagrees with its payload")
	}
	owner := i.inboxStateOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalInboxStateRecord(indexstore.InboxStateRecord{
		Key: key, ProjectionGeneration: generation, State: payload, EventID: event.EventID,
		Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.InboxStateRecord
	var existing indexstore.InboxStateRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListInboxStateRevisions(ctx, generation, indexstore.InboxStateQuery{
			Repository: key.Repository, Owner: key.Owner, Bucket: key.Bucket,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.InboxState(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	fold := foldInboxStateLineage(dropInboxStateRevision(revisions, candidate.EventID), candidate)
	class, err := i.classifyIngest(ctx, generation, event, inboxStateStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutInboxStateRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasWinner {
			return nil
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == fold.winner.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceInboxStateProjection(ctx, fold.winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeSettledGaps(ctx, event.EventID, class); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	if fold.hasWinner {
		projectionDigest = fold.winner.ProjectionDigest
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

type inboxStateFold struct {
	winner    indexstore.InboxStateRecord
	hasWinner bool
	retained  []indexstore.InboxStateRecord
	pending   map[string]struct{}
	rejected  map[string]indexstore.ReasonCode
}

// foldInboxStateLineage reduces one bucket's retained revisions.
//
// Nothing is merged. Two devices that acted on one notification without seeing
// each other produce two revisions, and exactly one of them is what a relay
// would keep; silently combining their fields would invent a state neither
// device signed. The loser is retained and marked so a device can see it lost
// and retry from the winner.
func foldInboxStateLineage(revisions []indexstore.InboxStateRecord, incoming indexstore.InboxStateRecord) inboxStateFold {
	byEvent := map[string]indexstore.InboxStateRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.InboxStateRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	rootAuthor := canonicalOwnerRoot(len(ordered), func(index int) (string, string, bool) {
		revision := ordered[index]
		return revision.Author, revision.Key.Owner, revision.PreviousEventID == ""
	})

	fold := inboxStateFold{
		pending:  map[string]struct{}{},
		rejected: map[string]indexstore.ReasonCode{},
	}
	eligible := map[string]bool{}
	for _, revision := range ordered {
		reason := inboxStateEligibility(revision, byEvent, eligible, rootAuthor)
		qualified := revision
		switch reason {
		case "":
			eligible[revision.EventID] = true
			qualified.Completeness = indexstore.CompletenessComplete
			qualified.Reason = ""
		case indexstore.ReasonMissingParent:
			fold.pending[revision.EventID] = struct{}{}
			qualified.Completeness = indexstore.CompletenessPendingParents
			qualified.Reason = reason
		default:
			fold.rejected[revision.EventID] = reason
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = reason
		}
		canonical, err := indexstore.CanonicalInboxStateRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		canonical.RowRevision = revision.RowRevision
		fold.retained = append(fold.retained, canonical)
		if reason != "" {
			continue
		}
		if !fold.hasWinner || replaceableEntityWins(fold.winner.CreatedAt, fold.winner.EventID, canonical.CreatedAt, canonical.EventID) {
			fold.winner, fold.hasWinner = canonical, true
		}
	}
	if fold.hasWinner && len(fold.pending) > 0 {
		fold.winner.Completeness = indexstore.CompletenessPendingParents
		fold.winner.Reason = indexstore.ReasonMissingParent
		if requalified, err := indexstore.CanonicalInboxStateRecord(fold.winner); err == nil {
			requalified.RowRevision = fold.winner.RowRevision
			fold.winner = requalified
		}
	}
	sortInboxStates(fold.retained)
	return fold
}

func inboxStateEligibility(revision indexstore.InboxStateRecord, all map[string]indexstore.InboxStateRecord, eligible map[string]bool, rootAuthor string) indexstore.ReasonCode {
	if revision.PreviousEventID == "" {
		if rootAuthor != "" && revision.Author != rootAuthor {
			return indexstore.ReasonInboxStateIdentityConflict
		}
		if err := protocol.ValidateInboxStateRoot(revision.State); err != nil {
			// A root revision claiming state its own action did not create is
			// asserting a history that never happened.
			return indexstore.ReasonInboxStateSuccessionInvalid
		}
		return ""
	}
	// Successors are judged by their predecessor pointer, not their signer: one
	// person reads on a phone and snoozes on a laptop, and both keys are theirs.
	predecessor, ok := all[revision.PreviousEventID]
	if !ok {
		return indexstore.ReasonMissingParent
	}
	if !eligible[predecessor.EventID] {
		return indexstore.ReasonMissingParent
	}
	if !replaceableEntityWins(predecessor.CreatedAt, predecessor.EventID, revision.CreatedAt, revision.EventID) {
		return indexstore.ReasonInboxStateSuccessionInvalid
	}
	if err := protocol.ValidateInboxStateSuccession(predecessor.State, revision.State); err != nil {
		return indexstore.ReasonInboxStateSuccessionInvalid
	}
	return ""
}

// inboxStateStanding is the fold reduced to the shared classification every entity
// owner persists: what this fold now says about every revision it retained, not
// only about the one that arrived.
func inboxStateStanding(fold inboxStateFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, fold.pending, fold.rejected)
}

func inboxStateDisposition(fold inboxStateFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := inboxStateStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// PrivateNotificationDelivery is one gift-wrapped delivery a recipient has
// already unsealed: the signed inner rumor plus the wrap it arrived in.
//
// The unwrap itself is not this package's business. What is, is that a delivery
// may only enter the index through this door -- never through the generic
// public ingest path, which refuses a plaintext notification operation outright.
type PrivateNotificationDelivery struct {
	// Inner is the signed kind-1900 notification/deliver rumor.
	Inner *gonostr.Event `json:"inner"`
	// Raw is the exact inner wire bytes, when the caller has them.
	Raw []byte `json:"raw,omitempty"`
	// WrapEventID is the kind-1059 gift wrap this rumor was unsealed from.
	WrapEventID string `json:"wrap_event_id,omitempty"`
	// Recipient is the principal whose key performed the decryption. It must
	// equal the delivery's own recipient: a rumor decrypted by somebody else is
	// evidence of a misdirected wrap, not a notification.
	Recipient string                 `json:"recipient"`
	Relay     string                 `json:"relay,omitempty"`
	Encoding  indexstore.RawEncoding `json:"encoding,omitempty"`
}

// IngestUnwrappedDelivery is the receiver's entry point.
//
// It takes an already-opened wrap and routes it through the same private door
// every delivery uses. The receiver proved only that this key could open the
// wrap; everything that decides whether the delivery is trustworthy -- the
// inner signature, the typed payload, the worker's grant -- is re-proved below.
func (i *Indexer) IngestUnwrappedDelivery(ctx context.Context, received nostrig.ReceivedNotificationDelivery) error {
	_, err := i.IngestPrivateNotificationDelivery(ctx, PrivateNotificationDelivery{
		Inner: received.Inner, WrapEventID: received.WrapEventID, Recipient: received.Recipient,
	})
	return err
}

// IngestPrivateNotificationDelivery verifies and projects one unwrapped
// delivery.
func (i *Indexer) IngestPrivateNotificationDelivery(ctx context.Context, delivery PrivateNotificationDelivery) (IngestResult, error) {
	if i == nil {
		return IngestResult{}, fmt.Errorf("indexer is nil")
	}
	if delivery.Inner == nil {
		return IngestResult{}, fmt.Errorf("private notification delivery requires the signed inner event")
	}
	raw := delivery.Raw
	encoding := delivery.Encoding
	if len(raw) == 0 {
		encoded, err := json.Marshal(delivery.Inner)
		if err != nil {
			return IngestResult{}, fmt.Errorf("encode inner delivery: %w", err)
		}
		raw, encoding = encoded, indexstore.RawEncodingCanonicalNostrJSON
	}
	if encoding == "" {
		encoding = indexstore.RawEncodingExactRelayWire
	}
	source := SourceEnvelope{Event: delivery.Inner, Raw: raw, Encoding: encoding, Relay: delivery.Relay}
	digest := indexstore.DigestBytes(raw)

	if !delivery.Inner.CheckID() {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageNIP01ID, indexstore.ReasonInvalidEventID)
	}
	// There is deliberately no signature check here. A NIP-59 rumor is unsigned
	// by construction: the sender's signature is on the seal, which unwrapping
	// already verified, and requiring one on the rumor would make every legal
	// delivery unopenable. What still has to hold is that the rumor's ID is
	// intact -- checked above -- and that the author it names holds the
	// notification-worker grant, which authorization below proves.
	decoded, err := protocol.DecodeEvent(delivery.Inner)
	if err != nil {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
	}
	operation, ok := decoded.(*protocol.Operation)
	if !ok || operation.Domain != protocol.DomainNotification {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
	}
	payload, err := protocol.DecodeNotificationDelivery(*operation, int64(delivery.Inner.CreatedAt))
	if err != nil {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
	}
	if delivery.Recipient != "" && delivery.Recipient != payload.Recipient {
		return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonCoordinateMismatch)
	}

	record := indexstore.ValidEventRecord{
		EventID: delivery.Inner.ID.Hex(), Kind: int(delivery.Inner.Kind), PubKey: delivery.Inner.PubKey.Hex(),
		CreatedAt: int64(delivery.Inner.CreatedAt), Repository: payload.Repository,
		OperationDomain: operation.Domain, OperationSelector: operation.Op,
		Raw: append([]byte(nil), raw...), RawDigest: digest, Encoding: encoding,
		InputSequence: i.nextInputSequence(), FirstSeenAt: receivedAt(source),
	}
	effective, quarantine, err := i.existingAuthorization(ctx, record.EventID)
	if err != nil {
		return IngestResult{}, err
	}
	if effective {
		if err := i.observeExisting(ctx, record, source); err != nil {
			return IngestResult{}, err
		}
		return IngestResult{Status: IngestDuplicate, EventID: record.EventID, RawDigest: record.RawDigest}, nil
	}
	// Re-wrapping is how a recipient recovers a delivery, so a quarantined
	// inner rumor is re-driven on rediscovery for the same reason every other
	// unsettled event is: the wrap arriving again is the occasion to retry the
	// decision that could not be settled.
	attempt := uint64(1)
	if quarantine.found {
		if err := i.observeExisting(ctx, record, source); err != nil {
			return IngestResult{}, err
		}
		attempt = quarantine.attempts + 1
	}
	return i.processNotificationDelivery(ctx, source, record, *operation, payload, delivery.WrapEventID, attempt)
}

// processNotificationDelivery retains one inner delivery and coalesces it into
// the recipient's inbox item.
func (i *Indexer) processNotificationDelivery(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.NotificationDeliveryV1, wrapEventID string, attempt uint64) (IngestResult, error) {
	decision := i.decideNotificationDelivery(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()

	key := indexstore.NotificationDeliveryKey{
		Repository: payload.Repository, Recipient: payload.Recipient, IdempotencyKey: payload.IdempotencyKey,
	}
	if key.Repository != event.Repository {
		return IngestResult{}, errIntegrity("notification delivery identity disagrees with its event")
	}
	owner := i.notificationDeliveryOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalNotificationDeliveryRecord(indexstore.NotificationDeliveryRecord{
		Key: key, ProjectionGeneration: generation, Delivery: payload, EventID: event.EventID,
		WrapEventID: wrapEventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		Policy: operation.Policy, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}

	var revisions []indexstore.NotificationDeliveryRecord
	var existing indexstore.NotificationItemRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListNotificationDeliveryRevisions(ctx, generation, indexstore.NotificationDeliveryQuery{
			Repository: key.Repository, Recipient: key.Recipient, IdempotencyKey: key.IdempotencyKey,
		})
		if e != nil {
			return e
		}
		existing, found, e = tx.NotificationItem(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}

	// A locally derived item may already exist for this key. Receiving a
	// delivery adds provenance to it rather than replacing it: the two paths
	// derived the same notification, which is the property the whole design
	// rests on.
	fold := foldNotificationDeliveries(dropDeliveryRevision(revisions, candidate.EventID), candidate, generation, found && existing.LocallyDerived)
	class, err := i.classifyIngest(ctx, generation, event, notificationDeliveryStanding(fold), receivedAt(source))
	if err != nil {
		return IngestResult{}, err
	}
	disposition, reason := class.incoming.disposition, class.incoming.reason
	status := class.incoming.status()

	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, class); err != nil {
			return err
		}
		for _, revision := range fold.retained {
			if err := tx.PutNotificationDeliveryRevision(ctx, revision); err != nil {
				return err
			}
		}
		if !fold.hasItem {
			return nil
		}
		expected := uint64(0)
		if found {
			if existing.ProjectionDigest == fold.item.ProjectionDigest {
				return nil
			}
			expected = existing.RowRevision
		}
		_, err := tx.ReplaceNotificationItemProjection(ctx, fold.item, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.closeGap(ctx, eventGapID(event.EventID, "authorization")); err != nil {
		return IngestResult{}, err
	}
	projectionDigest := ""
	if fold.hasItem {
		projectionDigest = fold.item.ProjectionDigest
	}
	return IngestResult{
		Status: status, EventID: event.EventID, RawDigest: event.RawDigest,
		Disposition: disposition, Reason: reason, ProjectionRevision: projectionDigest,
	}, nil
}

type notificationDeliveryFold struct {
	item     indexstore.NotificationItemRecord
	hasItem  bool
	retained []indexstore.NotificationDeliveryRecord
	rejected map[string]indexstore.ReasonCode
}

// foldNotificationDeliveries coalesces every retained delivery under one
// idempotency key into one inbox item.
//
// Delivery is at least once, so a repeated key is expected and means "this
// again". The earliest delivery, in the same (created_at, event_id) order used
// everywhere else, defines what the notification says; later deliveries that
// agree contribute only provenance. A later delivery that disagrees is a key
// reused for a different notification: it is refused rather than allowed to
// overwrite what the recipient was already told, because a recipient who saw
// the first one has no way to learn it changed.
func foldNotificationDeliveries(revisions []indexstore.NotificationDeliveryRecord, incoming indexstore.NotificationDeliveryRecord, generation string, locallyDerived bool) notificationDeliveryFold {
	byEvent := map[string]indexstore.NotificationDeliveryRecord{}
	for _, revision := range revisions {
		byEvent[revision.EventID] = revision
	}
	if incoming.EventID != "" {
		byEvent[incoming.EventID] = incoming
	}
	ordered := make([]indexstore.NotificationDeliveryRecord, 0, len(byEvent))
	for _, revision := range byEvent {
		ordered = append(ordered, revision)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	fold := notificationDeliveryFold{rejected: map[string]indexstore.ReasonCode{}}
	var canonicalDelivery protocol.NotificationDeliveryV1
	var innerEventIDs []string
	firstSeenAt := int64(0)
	for _, revision := range ordered {
		qualified := revision
		if !fold.hasItem {
			canonicalDelivery = revision.Delivery
			fold.hasItem = true
			firstSeenAt = revision.CreatedAt
		} else if !indexstore.SameNotification(canonicalDelivery, revision.Delivery) {
			fold.rejected[revision.EventID] = indexstore.ReasonNotificationIdempotencyConflict
			qualified.Completeness = indexstore.CompletenessBoundedIncomplete
			qualified.Reason = indexstore.ReasonNotificationIdempotencyConflict
			if stored, err := indexstore.CanonicalNotificationDeliveryRecord(qualified); err == nil {
				fold.retained = append(fold.retained, stored)
			}
			continue
		}
		qualified.Completeness = indexstore.CompletenessComplete
		qualified.Reason = ""
		stored, err := indexstore.CanonicalNotificationDeliveryRecord(qualified)
		if err != nil {
			fold.rejected[revision.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		fold.retained = append(fold.retained, stored)
		innerEventIDs = append(innerEventIDs, stored.EventID)
		if stored.CreatedAt < firstSeenAt {
			firstSeenAt = stored.CreatedAt
		}
	}
	if !fold.hasItem || len(innerEventIDs) == 0 {
		fold.hasItem = false
		sortDeliveryRevisions(fold.retained)
		return fold
	}
	item, err := indexstore.CanonicalNotificationItemRecord(indexstore.NotificationItemRecord{
		Key:                  indexstore.NotificationDeliveryKey{Repository: canonicalDelivery.Repository, Recipient: canonicalDelivery.Recipient, IdempotencyKey: canonicalDelivery.IdempotencyKey},
		ProjectionGeneration: generation,
		Delivery:             canonicalDelivery,
		Received:             true,
		LocallyDerived:       locallyDerived,
		InnerEventIDs:        innerEventIDs,
		FirstSeenAt:          firstSeenAt,
	})
	if err != nil {
		fold.hasItem = false
		sortDeliveryRevisions(fold.retained)
		return fold
	}
	fold.item = item
	sortDeliveryRevisions(fold.retained)
	return fold
}

// notificationDeliveryStanding is the coalescing fold reduced to the shared
// classification. Deliveries have no lineage to wait on, so nothing is ever
// pending here -- but a refold can still refuse a delivery it once kept, and
// that verdict belongs on the delivery's own recorded disposition.
func notificationDeliveryStanding(fold notificationDeliveryFold) foldStanding {
	retained := make([]string, 0, len(fold.retained))
	for _, revision := range fold.retained {
		retained = append(retained, revision.EventID)
	}
	return lineageFoldStanding(retained, nil, fold.rejected)
}

func notificationDeliveryDisposition(fold notificationDeliveryFold, eventID string) (indexstore.EventDisposition, IngestStatus, indexstore.ReasonCode) {
	standing := notificationDeliveryStanding(fold).of(eventID)
	return standing.disposition, standing.status(), standing.reason
}

// canonicalOwnerRoot picks the canonical root author of an owner-keyed lineage.
//
// The owner's own signature beats a delegate's because it is the most direct
// evidence there is; among delegates the lowest author wins so every reader
// agrees on the same one without depending on arrival order.
func canonicalOwnerRoot(count int, at func(int) (author, owner string, isRoot bool)) string {
	rootAuthor := ""
	for index := 0; index < count; index++ {
		author, owner, isRoot := at(index)
		if !isRoot {
			continue
		}
		switch {
		case rootAuthor == "":
			rootAuthor = author
		case author == owner && rootAuthor != owner:
			rootAuthor = author
		case rootAuthor != owner && author < rootAuthor:
			rootAuthor = author
		}
	}
	return rootAuthor
}

func sortNotificationPreferences(records []indexstore.NotificationPreferencesRecord) {
	sort.Slice(records, func(a, b int) bool {
		if records[a].CreatedAt != records[b].CreatedAt {
			return records[a].CreatedAt < records[b].CreatedAt
		}
		return records[a].EventID < records[b].EventID
	})
}

func sortInboxStates(records []indexstore.InboxStateRecord) {
	sort.Slice(records, func(a, b int) bool {
		if records[a].CreatedAt != records[b].CreatedAt {
			return records[a].CreatedAt < records[b].CreatedAt
		}
		return records[a].EventID < records[b].EventID
	})
}

func sortDeliveryRevisions(records []indexstore.NotificationDeliveryRecord) {
	sort.Slice(records, func(a, b int) bool {
		if records[a].CreatedAt != records[b].CreatedAt {
			return records[a].CreatedAt < records[b].CreatedAt
		}
		return records[a].EventID < records[b].EventID
	})
}

func dropNotificationPreferencesRevision(revisions []indexstore.NotificationPreferencesRecord, eventID string) []indexstore.NotificationPreferencesRecord {
	out := make([]indexstore.NotificationPreferencesRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == eventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

func dropInboxStateRevision(revisions []indexstore.InboxStateRecord, eventID string) []indexstore.InboxStateRecord {
	out := make([]indexstore.InboxStateRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == eventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}

func dropDeliveryRevision(revisions []indexstore.NotificationDeliveryRecord, eventID string) []indexstore.NotificationDeliveryRecord {
	out := make([]indexstore.NotificationDeliveryRecord, 0, len(revisions))
	for _, revision := range revisions {
		if revision.EventID == eventID {
			continue
		}
		out = append(out, revision)
	}
	return out
}
