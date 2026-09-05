package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type conversationOwner struct{ mu sync.Mutex }
type conversationOriginsOwner struct{ mu sync.Mutex }

func (i *Indexer) conversationOwner(key indexstore.ConversationTargetKey) *conversationOwner {
	value, _ := i.conversations.LoadOrStore(key, &conversationOwner{})
	return value.(*conversationOwner)
}
func (i *Indexer) conversationOriginsOwner(repository string) *conversationOriginsOwner {
	value, _ := i.conversationOrigins.LoadOrStore(repository, &conversationOriginsOwner{})
	return value.(*conversationOriginsOwner)
}

func (i *Indexer) processConversationOrigins(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, entity protocol.CollaborationEntity, payload protocol.ConversationOriginsV1, attempt uint64) (IngestResult, error) {
	decision := i.decideConversationOrigins(ctx, authorizationEvent(event, source), payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	if payload.Repository != event.Repository || entity.Scope != payload.Repository || entity.ID != protocol.ConversationOriginsEntityID {
		return IngestResult{}, errIntegrity("conversation origins identity mismatch")
	}
	owner := i.conversationOriginsOwner(event.Repository)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	candidate, err := indexstore.CanonicalConversationOriginsRecord(indexstore.ConversationOriginsRecord{
		Repository: event.Repository, ProjectionGeneration: generation, Origins: payload,
		EventID: event.EventID, Author: event.PubKey, CreatedAt: event.CreatedAt,
		AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence),
	})
	if err != nil {
		return IngestResult{}, err
	}
	var revisions []indexstore.ConversationOriginsRecord
	var current indexstore.ConversationOriginsRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		revisions, e = tx.ListConversationOriginsRevisions(ctx, generation, indexstore.ConversationOriginsQuery{Repository: event.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.ConversationOrigins(ctx, event.Repository, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	winner := candidate
	for _, revision := range revisions {
		if replaceableEntityWins(winner.CreatedAt, winner.EventID, revision.CreatedAt, revision.EventID) {
			winner = revision
		}
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied)); err != nil {
			return err
		}
		if err := tx.PutConversationOriginsRevision(ctx, candidate); err != nil {
			return err
		}
		expected := uint64(0)
		if found {
			if current.ProjectionDigest == winner.ProjectionDigest {
				return nil
			}
			expected = current.RowRevision
		}
		_, err := tx.ReplaceConversationOriginsProjection(ctx, winner, expected)
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.refreshRepositoryConversations(ctx, generation, event.Repository); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: winner.ProjectionDigest}, nil
}

func (i *Indexer) processConversationMutation(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, payload protocol.ConversationMutationV1, attempt uint64) (IngestResult, error) {
	decision := i.decideConversationMutation(ctx, authorizationEvent(event, source), operation, payload)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key := indexstore.ConversationTargetKey{Repository: event.Repository, Kind: payload.TargetKind, Target: payload.Target}
	owner := i.conversationOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return i.persistVerifiedInput(ctx, tx, source, event, evidence, generation, singleEventClassification(indexstore.DispositionApplied))
	})
	if err != nil {
		return IngestResult{}, err
	}
	projection, err := i.refoldConversationTarget(ctx, generation, key)
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Status: IngestApplied, EventID: event.EventID, RawDigest: event.RawDigest, Disposition: indexstore.DispositionApplied, ProjectionRevision: projection.ProjectionDigest}, nil
}

type conversationFoldEvent struct {
	id        string
	createdAt int64
	op        protocol.Operation
	payload   protocol.ConversationMutationV1
}

func (i *Indexer) refoldConversationTarget(ctx context.Context, generation string, key indexstore.ConversationTargetKey) (indexstore.ConversationProjectionRecord, error) {
	var inputs []indexstore.ReplayInput
	var current indexstore.ConversationProjectionRecord
	var found bool
	var targetFound bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		inputs, e = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: key.Repository})
		if e != nil {
			return e
		}
		current, found, e = tx.ConversationProjection(ctx, key, generation)
		if e != nil {
			return e
		}
		if key.Kind == protocol.ConversationTargetTask {
			_, targetFound, e = tx.Task(ctx, indexstore.TaskKey{Repository: key.Repository, TaskID: key.Target}, generation)
		} else {
			intakeKey, parseErr := indexstore.IntakeRequestKeyForCoordinate(key.Target)
			if parseErr != nil {
				return parseErr
			}
			_, targetFound, e = tx.IntakeTriage(ctx, intakeKey, generation)
		}
		return e
	})
	if err != nil {
		return indexstore.ConversationProjectionRecord{}, err
	}
	events := []conversationFoldEvent{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) || input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != protocol.DomainConversation {
			continue
		}
		var nostrEvent gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &nostrEvent); err != nil {
			return indexstore.ConversationProjectionRecord{}, err
		}
		op, err := protocol.ValidateOperationEvent(&nostrEvent)
		if err != nil {
			return indexstore.ConversationProjectionRecord{}, err
		}
		payload, err := protocol.DecodeConversationMutation(*op)
		if err != nil {
			return indexstore.ConversationProjectionRecord{}, err
		}
		if payload.TargetKind == key.Kind && payload.Target == key.Target {
			events = append(events, conversationFoldEvent{id: input.Event.EventID, createdAt: input.Event.CreatedAt, op: *op, payload: payload})
		}
	}
	sort.Slice(events, func(a, b int) bool {
		if events[a].createdAt != events[b].createdAt {
			return events[a].createdAt < events[b].createdAt
		}
		return events[a].id < events[b].id
	})
	byID := map[string]conversationFoldEvent{}
	for _, event := range events {
		byID[event.id] = event
	}
	eligible := map[string]bool{}
	ancestors := map[string]map[string]struct{}{}
	live := map[string]map[string]protocol.ConversationReferenceV1{}
	applied, pending, rejected := []string{}, []string{}, []string{}
	for _, event := range events {
		missing := !targetFound
		ancestry := map[string]struct{}{}
		for _, parent := range event.op.Parents {
			if _, ok := byID[parent]; !ok || !eligible[parent] {
				missing = true
				continue
			}
			ancestry[parent] = struct{}{}
			for ancestor := range ancestors[parent] {
				ancestry[ancestor] = struct{}{}
			}
		}
		if missing {
			pending = append(pending, event.id)
			continue
		}
		if event.op.Op == protocol.OpConversationLink {
			evidence, err := i.conversationLinkEvidence(ctx, generation, key, event)
			if err != nil {
				return indexstore.ConversationProjectionRecord{}, err
			}
			if evidence == conversationEvidenceMissing {
				pending = append(pending, event.id)
				continue
			}
			if evidence == conversationEvidenceDenied {
				rejected = append(rejected, event.id)
				continue
			}
			if _, ok := live[event.payload.ReferenceID]; !ok && len(live) >= protocol.MaxConversationReferences {
				rejected = append(rejected, event.id)
				continue
			}
			if live[event.payload.ReferenceID] == nil {
				live[event.payload.ReferenceID] = map[string]protocol.ConversationReferenceV1{}
			}
			live[event.payload.ReferenceID][event.id] = *event.payload.Reference
		} else {
			removed := false
			for dot := range live[event.payload.ReferenceID] {
				if _, ok := ancestry[dot]; ok {
					delete(live[event.payload.ReferenceID], dot)
					removed = true
				}
			}
			if !removed {
				rejected = append(rejected, event.id)
				continue
			}
			if len(live[event.payload.ReferenceID]) == 0 {
				delete(live, event.payload.ReferenceID)
			}
		}
		eligible[event.id] = true
		ancestors[event.id] = ancestry
		applied = append(applied, event.id)
	}
	frontierSet := map[string]struct{}{}
	for _, id := range applied {
		frontierSet[id] = struct{}{}
	}
	for _, event := range events {
		if eligible[event.id] {
			for _, parent := range event.op.Parents {
				delete(frontierSet, parent)
			}
		}
	}
	frontier := make([]string, 0, len(frontierSet))
	for id := range frontierSet {
		frontier = append(frontier, id)
	}
	sort.Strings(frontier)
	references := make([]indexstore.ConversationReferenceState, 0, len(live))
	for id, dots := range live {
		ids := make([]string, 0, len(dots))
		for dot := range dots {
			ids = append(ids, dot)
		}
		sort.Strings(ids)
		references = append(references, indexstore.ConversationReferenceState{ReferenceID: id, Reference: dots[ids[len(ids)-1]]})
	}
	sort.Slice(references, func(a, b int) bool { return references[a].ReferenceID < references[b].ReferenceID })
	sort.Strings(applied)
	sort.Strings(pending)
	sort.Strings(rejected)
	completeness := indexstore.CompletenessComplete
	reason := indexstore.ReasonCode("")
	if len(pending) > 0 {
		completeness = indexstore.CompletenessPendingParents
		reason = indexstore.ReasonProjectionUnavailable
	}
	projection, err := indexstore.CanonicalConversationProjectionRecord(indexstore.ConversationProjectionRecord{Key: key, ProjectionGeneration: generation, References: references, AppliedEventIDs: applied, PendingEventIDs: pending, RejectedEventIDs: rejected, Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), Completeness: completeness, Reason: reason})
	if err != nil {
		return projection, err
	}
	expected := uint64(0)
	if found {
		expected = current.RowRevision
	}
	if found && current.ProjectionDigest == projection.ProjectionDigest {
		projection.RowRevision = current.RowRevision
		return projection, nil
	}
	var revision uint64
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		var e error
		revision, e = tx.ReplaceConversationProjection(ctx, projection, expected)
		return e
	})
	projection.RowRevision = revision
	return projection, err
}

type conversationEvidence uint8

const (
	conversationEvidenceReady conversationEvidence = iota
	conversationEvidenceMissing
	conversationEvidenceDenied
)

func (i *Indexer) conversationLinkEvidence(ctx context.Context, generation string, key indexstore.ConversationTargetKey, event conversationFoldEvent) (conversationEvidence, error) {
	var origins indexstore.ConversationOriginsRecord
	var originsFound bool
	status := conversationEvidenceReady
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		origins, originsFound, e = tx.ConversationOriginsRevision(ctx, key.Repository, generation, event.payload.OriginsEventID)
		if e != nil || !originsFound {
			status = conversationEvidenceMissing
			return e
		}
		if key.Kind == protocol.ConversationTargetTask {
			customer, found, loadErr := tx.CustomerRevision(ctx, key.Repository, generation, event.payload.CustomerEventID)
			if loadErr != nil {
				return loadErr
			}
			if !found {
				status = conversationEvidenceMissing
				return nil
			}
			if customer.CreatedAt > event.createdAt || customer.Coordinate != event.payload.Customer || customer.Customer.Archived() {
				status = conversationEvidenceDenied
				return nil
			}
			linked := false
			for _, link := range customer.Customer.RequestLinks {
				if link.Kind == protocol.CustomerRequestTask && link.Ref == key.Target {
					linked = true
					break
				}
			}
			if !linked {
				status = conversationEvidenceDenied
			}
		}
		return nil
	})
	if err != nil {
		return conversationEvidenceMissing, err
	}
	if status != conversationEvidenceReady {
		return status, nil
	}
	if origins.CreatedAt > event.createdAt {
		return conversationEvidenceDenied, nil
	}
	if !protocol.ConversationOriginAllowed(origins.Origins, event.payload.Reference.URL) {
		return conversationEvidenceDenied, nil
	}
	return conversationEvidenceReady, nil
}

func (i *Indexer) refreshRepositoryConversations(ctx context.Context, generation, repository string) error {
	var inputs []indexstore.ReplayInput
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		inputs, e = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository})
		return e
	}); err != nil {
		return err
	}
	keys := map[indexstore.ConversationTargetKey]struct{}{}
	for _, input := range inputs {
		if input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != protocol.DomainConversation {
			continue
		}
		var event gonostr.Event
		if json.Unmarshal(input.Event.Raw, &event) != nil {
			continue
		}
		op, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			continue
		}
		payload, err := protocol.DecodeConversationMutation(*op)
		if err != nil {
			continue
		}
		keys[indexstore.ConversationTargetKey{Repository: repository, Kind: payload.TargetKind, Target: payload.Target}] = struct{}{}
	}
	ordered := make([]indexstore.ConversationTargetKey, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].Kind != ordered[b].Kind {
			return ordered[a].Kind < ordered[b].Kind
		}
		return ordered[a].Target < ordered[b].Target
	})
	for _, key := range ordered {
		owner := i.conversationOwner(key)
		owner.mu.Lock()
		_, err := i.refoldConversationTarget(ctx, generation, key)
		owner.mu.Unlock()
		if err != nil {
			return fmt.Errorf("refresh conversation %s: %w", key.Target, err)
		}
	}
	return nil
}
