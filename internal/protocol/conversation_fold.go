package protocol

import "sort"

// The pure conversation fold: the observed-remove set both languages must
// compute identically. The indexer calls this over retained events with
// evidence verdicts it resolved from its projections; the browser peer calls
// the certified TS port over the same inputs. Neither side may fold
// differently, which is why the function takes no store and no clock.

// ConversationEvidenceVerdict is the closed evidence answer for one link
// event: whether its pinned origins (and, for task targets, customer)
// revisions are retained and allow it.
type ConversationEvidenceVerdict string

const (
	ConversationEvidenceReady   ConversationEvidenceVerdict = "ready"
	ConversationEvidenceMissing ConversationEvidenceVerdict = "missing"
	ConversationEvidenceDenied  ConversationEvidenceVerdict = "denied"
)

// ConversationFoldEventV1 is one authorized conversation operation.
type ConversationFoldEventV1 struct {
	EventID   string                 `json:"event_id"`
	CreatedAt int64                  `json:"created_at"`
	Op        OperationName          `json:"op"`
	Parents   []string               `json:"parents,omitempty"`
	Payload   ConversationMutationV1 `json:"payload"`
}

// ConversationFoldInputV1 is everything the fold may lawfully depend on.
type ConversationFoldInputV1 struct {
	TargetKind  ConversationTargetKind    `json:"target_kind"`
	Target      string                    `json:"target"`
	TargetFound bool                      `json:"target_found"`
	Events      []ConversationFoldEventV1 `json:"events,omitempty"`
	// Evidence maps a link event ID to its verdict. A link event absent from
	// the map has missing evidence: the fold never guesses.
	Evidence map[string]ConversationEvidenceVerdict `json:"evidence,omitempty"`
}

// ConversationReferenceStateV1 is one live reference and its identity.
type ConversationReferenceStateV1 struct {
	ReferenceID string                  `json:"reference_id"`
	Reference   ConversationReferenceV1 `json:"reference"`
}

// ConversationFoldResultV1 is the deterministic projection of one target.
type ConversationFoldResultV1 struct {
	References     []ConversationReferenceStateV1 `json:"references,omitempty"`
	Applied        []string                       `json:"applied,omitempty"`
	Pending        []string                       `json:"pending,omitempty"`
	Rejected       []string                       `json:"rejected,omitempty"`
	Frontier       []string                       `json:"frontier,omitempty"`
	FrontierDigest string                         `json:"frontier_digest"`
	// Complete is false while any event is pending: a projection missing part
	// of what it implies must say so.
	Complete bool `json:"complete"`
}

// FoldConversationHistory folds link/unlink operations for one target.
//
// Events are ordered by (created_at, event_id) regardless of arrival order. A
// link applies when its target exists, its causal parents are eligible, and
// its evidence verdict is ready; missing evidence leaves it pending, a denied
// verdict rejects it. An unlink removes exactly the link dots in its
// ancestry — a concurrent re-link survives — and an unlink that removes
// nothing is rejected. At most MaxConversationReferences live references; a
// link past the bound is rejected deterministically in fold order.
func FoldConversationHistory(input ConversationFoldInputV1) ConversationFoldResultV1 {
	events := append([]ConversationFoldEventV1(nil), input.Events...)
	sort.Slice(events, func(a, b int) bool {
		if events[a].CreatedAt != events[b].CreatedAt {
			return events[a].CreatedAt < events[b].CreatedAt
		}
		return events[a].EventID < events[b].EventID
	})
	byID := map[string]ConversationFoldEventV1{}
	for _, event := range events {
		byID[event.EventID] = event
	}
	eligible := map[string]bool{}
	ancestors := map[string]map[string]struct{}{}
	live := map[string]map[string]ConversationReferenceV1{}
	applied, pending, rejected := []string{}, []string{}, []string{}
	for _, event := range events {
		missing := !input.TargetFound
		ancestry := map[string]struct{}{}
		for _, parent := range event.Parents {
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
			pending = append(pending, event.EventID)
			continue
		}
		if event.Op == OpConversationLink {
			verdict, ok := input.Evidence[event.EventID]
			if !ok || verdict == ConversationEvidenceMissing {
				pending = append(pending, event.EventID)
				continue
			}
			if verdict == ConversationEvidenceDenied {
				rejected = append(rejected, event.EventID)
				continue
			}
			if _, ok := live[event.Payload.ReferenceID]; !ok && len(live) >= MaxConversationReferences {
				rejected = append(rejected, event.EventID)
				continue
			}
			if live[event.Payload.ReferenceID] == nil {
				live[event.Payload.ReferenceID] = map[string]ConversationReferenceV1{}
			}
			reference := ConversationReferenceV1{}
			if event.Payload.Reference != nil {
				reference = *event.Payload.Reference
			}
			live[event.Payload.ReferenceID][event.EventID] = reference
		} else {
			removed := false
			for dot := range live[event.Payload.ReferenceID] {
				if _, ok := ancestry[dot]; ok {
					delete(live[event.Payload.ReferenceID], dot)
					removed = true
				}
			}
			if !removed {
				rejected = append(rejected, event.EventID)
				continue
			}
			if len(live[event.Payload.ReferenceID]) == 0 {
				delete(live, event.Payload.ReferenceID)
			}
		}
		eligible[event.EventID] = true
		ancestors[event.EventID] = ancestry
		applied = append(applied, event.EventID)
	}
	frontierSet := map[string]struct{}{}
	for _, id := range applied {
		frontierSet[id] = struct{}{}
	}
	for _, event := range events {
		if eligible[event.EventID] {
			for _, parent := range event.Parents {
				delete(frontierSet, parent)
			}
		}
	}
	frontier := make([]string, 0, len(frontierSet))
	for id := range frontierSet {
		frontier = append(frontier, id)
	}
	sort.Strings(frontier)
	references := make([]ConversationReferenceStateV1, 0, len(live))
	for id, dots := range live {
		ids := make([]string, 0, len(dots))
		for dot := range dots {
			ids = append(ids, dot)
		}
		sort.Strings(ids)
		references = append(references, ConversationReferenceStateV1{ReferenceID: id, Reference: dots[ids[len(ids)-1]]})
	}
	sort.Slice(references, func(a, b int) bool { return references[a].ReferenceID < references[b].ReferenceID })
	sort.Strings(applied)
	sort.Strings(pending)
	sort.Strings(rejected)
	return ConversationFoldResultV1{
		References: references, Applied: applied, Pending: pending, Rejected: rejected,
		Frontier: frontier, FrontierDigest: FrontierDigest(frontier), Complete: len(pending) == 0,
	}
}
