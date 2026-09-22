package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (i *Indexer) processGateResponse(ctx context.Context, source SourceEnvelope, event indexstore.ValidEventRecord, operation protocol.Operation, response protocol.GateResponseV1, attempt uint64) (IngestResult, error) {
	decision := i.decideOperation(ctx, authorizationEvent(event, source), operation)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, event, decision, attempt, false)
	}
	generation, release, err := i.beginRepositoryRound(ctx, event.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	key := indexstore.GateKey{Repository: event.Repository, SourceTaskID: operation.TaskID, GateID: response.GateID}
	owner := i.gateOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	var current indexstore.GateStateRecord
	var found bool
	if err = i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		current, found, e = tx.GateState(ctx, key, generation)
		return e
	}); err != nil {
		return IngestResult{}, err
	}
	evidence, err := authorizationEvidence(event, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	accepted := !found || current.RunID == response.RunID
	if accepted && response.ExpectedProofRevision != "" {
		accepted = found && response.ExpectedProofRevision == current.ProofRevision
	}
	state := current
	if !found {
		state = indexstore.GateStateRecord{Key: key, ProjectionGeneration: generation, RunID: response.RunID, Completeness: indexstore.CompletenessComplete, Responses: []indexstore.GateResponseEvent{}}
	}
	if accepted {
		state.Responses = append(state.Responses, indexstore.GateResponseEvent{EventID: event.EventID, PubKey: event.PubKey, CreatedAt: event.CreatedAt, Parents: append([]string(nil), operation.Parents...), Response: response, AuthorizationEvidenceCoordinate: evidenceCoordinate(evidence)})
		state = reduceGateState(state)
	}
	disposition := indexstore.DispositionApplied
	reason := indexstore.ReasonCode("")
	status := IngestApplied
	pending := false
	if accepted {
		for _, candidate := range state.Responses {
			if candidate.EventID == event.EventID {
				pending = !gateResponseApplied(candidate.EventID, state.Responses, map[string]bool{})
				break
			}
		}
	}
	if !accepted {
		disposition = indexstore.DispositionRejectedMaterializer
		reason = indexstore.ReasonMaterializerRejected
		status = IngestRejected
	} else if pending {
		disposition = indexstore.DispositionPendingParent
		reason = indexstore.ReasonMissingParent
		status = IngestPendingParent
	}
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, e := tx.PutValidEvent(ctx, event); e != nil {
			return e
		}
		if source.Relay != "" {
			if e := tx.ObserveValidEvent(ctx, validObservation(event, source)); e != nil {
				return e
			}
		}
		if e := tx.PutAuthorizationEvidence(ctx, evidence); e != nil {
			return e
		}
		if e := tx.ClearQuarantine(ctx, event.EventID); e != nil {
			return e
		}
		if e := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: event.EventID, Task: indexstore.TaskKey{Repository: key.Repository, TaskID: key.SourceTaskID}, Disposition: disposition, Reason: reason, AppliedAt: receivedAt(source)}); e != nil {
			return e
		}
		if accepted {
			expected := uint64(0)
			if found {
				expected = current.RowRevision
			}
			_, e := tx.ReplaceGateStateProjection(ctx, state, expected)
			if e != nil {
				return e
			}
			for _, candidate := range state.Responses {
				applied := gateResponseApplied(candidate.EventID, state.Responses, map[string]bool{})
				d := indexstore.DispositionApplied
				r := indexstore.ReasonCode("")
				if !applied {
					d = indexstore.DispositionPendingParent
					r = indexstore.ReasonMissingParent
				}
				if e := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: candidate.EventID, Task: indexstore.TaskKey{Repository: key.Repository, TaskID: key.SourceTaskID}, Disposition: d, Reason: r, AppliedAt: receivedAt(source)}); e != nil {
					return e
				}
			}
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	var gapErr error
	if accepted {
		for _, candidate := range state.Responses {
			if gateResponseApplied(candidate.EventID, state.Responses, map[string]bool{}) {
				gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(candidate.EventID, "pending")))
			}
		}
	}
	if pending {
		_ = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.OpenGap(ctx, eventGap(event.EventID, "pending", key.Repository, source, indexstore.ReasonMissingParent, "gate frontier parent is missing"))
		})
	}
	gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(event.EventID, "authorization")))
	if gapErr != nil {
		return IngestResult{}, gapErr
	}
	return IngestResult{Status: status, EventID: event.EventID, RawDigest: event.RawDigest, Task: indexstore.TaskKey{Repository: key.Repository, TaskID: key.SourceTaskID}, Disposition: disposition, Reason: reason, ProjectionRevision: state.ProofRevision}, nil
}

func reduceGateState(input indexstore.GateStateRecord) indexstore.GateStateRecord {
	state := input
	byID := map[string]indexstore.GateResponseEvent{}
	for _, r := range state.Responses {
		byID[r.EventID] = r
	}
	applied := map[string]bool{}
	pending := false
	for id := range byID {
		ok := gateResponseApplied(id, state.Responses, map[string]bool{})
		applied[id] = ok
		if !ok {
			pending = true
		}
	}
	frontier := []string{}
	for id, ok := range applied {
		if ok {
			frontier = append(frontier, id)
		}
	}
	for _, candidate := range frontier {
		for _, other := range frontier {
			if candidate != other && gateAncestor(candidate, other, byID, map[string]bool{}) {
				applied[candidate] = false
				break
			}
		}
	}
	frontier = frontier[:0]
	for id, ok := range applied {
		if ok {
			frontier = append(frontier, id)
		}
	}
	sort.Strings(frontier)
	state.Frontier = frontier
	state.Completeness = indexstore.CompletenessComplete
	if pending {
		state.Completeness = indexstore.CompletenessPendingParents
	}
	state.WinnerEventID = ""
	var winner indexstore.GateResponseEvent
	for _, id := range frontier {
		candidate := byID[id]
		// Gate responses are kind-1900 operations that accumulate in a causal DAG;
		// the winner is the frontier tip by highest created_at, then highest event id.
		// That is the certified materializer causal last-write-wins rule
		// (materializer.compareVersion / versionWinner), NOT the NIP-01 replaceable
		// tie-break -- gate is not a 30910 replaceable entity and has no web
		// supersedes() counterpart, so it must stay highest-id to match the
		// corpus-certified fold rather than route through replaceableEntityWins.
		// reduceGateState is the single implementation shared by the live and rebuild
		// paths, so the two cannot diverge. See nostrig-9xac.
		if state.WinnerEventID == "" || winner.CreatedAt < candidate.CreatedAt || winner.CreatedAt == candidate.CreatedAt && winner.EventID < candidate.EventID {
			winner = candidate
			state.WinnerEventID = id
		}
	}
	state.Decision = winner.Response.Decision
	state.AuthorizationEvidenceCoordinate = winner.AuthorizationEvidenceCoordinate
	proof, _ := json.Marshal(struct {
		Frontier []string              `json:"frontier"`
		Winner   string                `json:"winner"`
		Decision protocol.GateDecision `json:"decision"`
	}{frontier, state.WinnerEventID, state.Decision})
	state.ProofRevision = indexstore.DigestBytes(proof)
	return indexstore.CanonicalGateStateRecord(state)
}

func gateResponseApplied(id string, responses []indexstore.GateResponseEvent, visiting map[string]bool) bool {
	byID := map[string]indexstore.GateResponseEvent{}
	for _, r := range responses {
		byID[r.EventID] = r
	}
	var visit func(string) bool
	visit = func(current string) bool {
		r, ok := byID[current]
		if !ok || visiting[current] {
			return false
		}
		visiting[current] = true
		defer delete(visiting, current)
		for _, p := range r.Parents {
			if !visit(p) {
				return false
			}
		}
		return true
	}
	return visit(id)
}
func gateAncestor(ancestor, descendant string, byID map[string]indexstore.GateResponseEvent, seen map[string]bool) bool {
	if seen[descendant] {
		return false
	}
	seen[descendant] = true
	defer delete(seen, descendant)
	for _, p := range byID[descendant].Parents {
		if p == ancestor || gateAncestor(ancestor, p, byID, seen) {
			return true
		}
	}
	return false
}
