package project

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// HealthUpdate is one signed project-health update as the fold sees it.
//
// It is a value type rather than a store record so the fold can be exercised,
// permuted, and reasoned about without a database, and so the reducer and the
// index cannot drift into two different ideas of what an update is.
type HealthUpdate struct {
	EventID   string                 `json:"event_id"`
	Author    string                 `json:"author"`
	CreatedAt int64                  `json:"created_at"`
	Health    protocol.ProjectHealth `json:"health"`
	Narrative string                 `json:"narrative"`
	// Parents are the causal predecessors this update claims. They are the only
	// ordering evidence: wall-clock time is a tiebreak, never a cause.
	Parents []string `json:"parents,omitempty"`
	// ProjectEventID is the project revision the author described.
	ProjectEventID string `json:"project_event_id"`
}

// HealthDisposition is the closed vocabulary of what a fold did with an update.
type HealthDisposition string

const (
	// HealthApplied means the update is part of the reduced history.
	HealthApplied HealthDisposition = "applied"
	// HealthPending means a claimed parent has not been observed. The update is
	// retained: the parent's later arrival releases it with no special path.
	HealthPending HealthDisposition = "pending"
	// HealthRejected means the update can never apply.
	HealthRejected HealthDisposition = "rejected"
)

// HealthProjection is the reduced health of one project.
type HealthProjection struct {
	// Seed is the project entity's immutable initial health.
	Seed protocol.ProjectHealth `json:"seed"`
	// Health is the effective health: the current winner, or Seed when no
	// update has applied.
	Health protocol.ProjectHealth `json:"health"`
	// CurrentEventID is the update Health came from; empty while Health is Seed.
	CurrentEventID string `json:"current_event_id,omitempty"`
	// Frontier is the causally maximal applied set, sorted. An update that every
	// later update descends from is not on it.
	Frontier []string `json:"frontier"`
	// History is every applied update in deterministic causal order: an
	// ancestor always precedes its descendants, and concurrent updates are
	// ordered by (created_at, event_id).
	History []string `json:"history"`
	// Complete is false when any update is pending, because a missing parent
	// could still place an unseen update after the current winner.
	Complete bool                  `json:"complete"`
	Reason   indexstore.ReasonCode `json:"reason,omitempty"`
}

// HealthFold is one reduction: the projection plus what happened to every
// update that took part in it.
type HealthFold struct {
	Projection   HealthProjection                 `json:"projection"`
	Dispositions map[string]HealthDisposition     `json:"dispositions"`
	Reasons      map[string]indexstore.ReasonCode `json:"reasons,omitempty"`
}

// Disposition reports what the fold did with one event ID.
func (f HealthFold) Disposition(eventID string) HealthDisposition {
	if disposition, ok := f.Dispositions[eventID]; ok {
		return disposition
	}
	return HealthRejected
}

// FoldHealth reduces every retained health update of one project.
//
// The reduction is causal, not chronological. An update's parents say what it
// was written against, so an update that descends from another supersedes it
// however the two are timestamped; only genuinely concurrent updates fall back
// to `(created_at, event_id)`, which is the same tiebreak replaceable events
// use. That is what makes the result independent of the order updates arrived
// in, which is the whole reason health is a stream rather than a field.
//
// An update naming a parent this workspace has not observed is pending, not
// dropped and not rejected: the parent may still arrive, and until it does the
// projection is qualified rather than reported as settled.
func FoldHealth(updates []HealthUpdate, seed protocol.ProjectHealth) HealthFold {
	fold := HealthFold{
		Projection:   HealthProjection{Seed: seed, Health: seed, Frontier: []string{}, History: []string{}, Complete: true},
		Dispositions: map[string]HealthDisposition{},
		Reasons:      map[string]indexstore.ReasonCode{},
	}
	if !seed.Valid() {
		fold.Projection.Complete = false
		fold.Projection.Reason = indexstore.ReasonMalformedProtocol
		return fold
	}

	unique := make(map[string]HealthUpdate, len(updates))
	for _, update := range updates {
		if update.EventID == "" {
			continue
		}
		// Repeated event IDs are the same signed statement, so a duplicate
		// ingest is idempotent rather than a second entry in the history.
		unique[update.EventID] = update
	}
	ordered := make([]HealthUpdate, 0, len(unique))
	for _, update := range unique {
		ordered = append(ordered, update)
	}
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})

	applied := make([]HealthUpdate, 0, len(ordered))
	for _, update := range ordered {
		if !update.Health.Valid() {
			fold.Dispositions[update.EventID] = HealthRejected
			fold.Reasons[update.EventID] = indexstore.ReasonMalformedProtocol
			continue
		}
		missing := false
		for _, parent := range update.Parents {
			if _, ok := unique[parent]; !ok {
				missing = true
				break
			}
		}
		if missing {
			fold.Dispositions[update.EventID] = HealthPending
			fold.Reasons[update.EventID] = indexstore.ReasonMissingParent
			continue
		}
		fold.Dispositions[update.EventID] = HealthApplied
		applied = append(applied, update)
	}

	// A pending update's parent could be an update that has not arrived, and
	// that unseen update could descend from the current winner. Reporting the
	// winner as settled would state a health nothing yet supports.
	for _, disposition := range fold.Dispositions {
		if disposition == HealthPending {
			fold.Projection.Complete = false
			fold.Projection.Reason = ReasonProjectHealthPendingParents
			break
		}
	}
	if len(applied) == 0 {
		return fold
	}

	// A parent edge only counts when the parent also applied; a pending or
	// rejected parent cannot transmit dominance it never had.
	appliedSet := make(map[string]HealthUpdate, len(applied))
	for _, update := range applied {
		appliedSet[update.EventID] = update
	}
	ancestors := map[string]map[string]struct{}{}
	fold.Projection.History = topologicalHealthOrder(applied, appliedSet, ancestors)

	dominated := map[string]struct{}{}
	for _, update := range applied {
		for parent := range ancestors[update.EventID] {
			dominated[parent] = struct{}{}
		}
	}
	frontier := make([]string, 0, len(applied))
	for _, update := range applied {
		if _, ok := dominated[update.EventID]; !ok {
			frontier = append(frontier, update.EventID)
		}
	}
	sort.Strings(frontier)
	fold.Projection.Frontier = frontier

	// The winner is the causally maximal head; concurrent heads resolve by the
	// same total order a relay would use for two replaceable events.
	winner := appliedSet[frontier[0]]
	for _, id := range frontier[1:] {
		candidate := appliedSet[id]
		if candidate.CreatedAt > winner.CreatedAt ||
			(candidate.CreatedAt == winner.CreatedAt && candidate.EventID > winner.EventID) {
			winner = candidate
		}
	}
	fold.Projection.Health = winner.Health
	fold.Projection.CurrentEventID = winner.EventID
	return fold
}

// topologicalHealthOrder returns the applied updates in deterministic causal
// order and fills each update's transitive ancestor set.
//
// Ordering is a repeated selection of the smallest ready update rather than a
// depth-first walk, because a depth-first walk's output depends on which root
// it happens to start from; selecting the smallest ready update depends only on
// the graph and the tiebreak.
func topologicalHealthOrder(applied []HealthUpdate, appliedSet map[string]HealthUpdate, ancestors map[string]map[string]struct{}) []string {
	remaining := make(map[string]HealthUpdate, len(applied))
	for _, update := range applied {
		remaining[update.EventID] = update
	}
	order := make([]string, 0, len(applied))
	emitted := map[string]struct{}{}
	for len(remaining) > 0 {
		ready := make([]HealthUpdate, 0, len(remaining))
		for _, update := range remaining {
			isReady := true
			for _, parent := range update.Parents {
				if _, isApplied := appliedSet[parent]; !isApplied {
					continue
				}
				if _, done := emitted[parent]; !done {
					isReady = false
					break
				}
			}
			if isReady {
				ready = append(ready, update)
			}
		}
		if len(ready) == 0 {
			// A cycle among applied updates is impossible on signed events --
			// an event ID commits to its parents -- but emitting the remainder
			// deterministically is better than looping forever if one appears.
			for _, update := range remaining {
				ready = append(ready, update)
			}
		}
		sort.Slice(ready, func(a, b int) bool {
			if ready[a].CreatedAt != ready[b].CreatedAt {
				return ready[a].CreatedAt < ready[b].CreatedAt
			}
			return ready[a].EventID < ready[b].EventID
		})
		next := ready[0]
		order = append(order, next.EventID)
		emitted[next.EventID] = struct{}{}
		delete(remaining, next.EventID)

		set := map[string]struct{}{}
		for _, parent := range next.Parents {
			if _, isApplied := appliedSet[parent]; !isApplied {
				continue
			}
			set[parent] = struct{}{}
			for grandparent := range ancestors[parent] {
				set[grandparent] = struct{}{}
			}
		}
		ancestors[next.EventID] = set
	}
	return order
}
