// Package cycle resolves timebox cycles together with the evidence a
// resolution rests on.
//
// A cycle answer is never just a record. Its live scope counts tasks the
// workspace may not have finished fetching, its place in the scope's sequence
// depends on predecessors that may not have arrived, and its velocity figures
// are only authoritative once closed. Every shape here therefore carries its
// own completeness, so a caller that is about to authorize something can demand
// settled evidence and a caller that is only displaying state can accept
// qualified evidence knowingly -- but neither can mistake one for the other.
//
// This file is the vocabulary only. The reducers, the sequence-chain fold, and
// the store-backed resolver that produce these shapes land with the projection
// they read.
package cycle

import (
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Key identifies one cycle projection. The logical key is the stable coordinate
// rather than the scope and id: two roots may claim the same id in one scope,
// and only the coordinate says which one a task actually named.
type Key struct {
	Repository string `json:"repository"`
	// Coordinate is the stable cycle coordinate fixed by the root revision.
	Coordinate string `json:"coordinate"`
}

// ResolutionRequest selects one cycle or one listing of cycles.
type ResolutionRequest struct {
	Repository string `json:"repository"`
	// Coordinate names the stable cycle. It is empty for a listing.
	Coordinate string `json:"coordinate,omitempty"`
	// EventID pins an exact retained revision. It is how an already-signed
	// task move is re-checked against the revision it actually described.
	EventID string `json:"event_id,omitempty"`
	// Scope restricts a listing to one team or repository scope.
	Scope string `json:"scope,omitempty"`
	// RequireComplete refuses a qualified projection. A caller that is about to
	// authorize a mutation sets it; a caller that is only displaying state need
	// not.
	RequireComplete bool `json:"require_complete"`
}

// Revision is one projected cycle revision: the signed payload plus the facts
// optimistic concurrency is decided on.
//
// It is declared here rather than in the index store because the publication
// path needs to state what it reads before any projection exists to read it.
// The store-backed projection is adapted into this shape; nothing downstream
// depends on the storage row.
type Revision struct {
	Key Key `json:"key"`
	// EventID is the exact revision. It is the compare-and-swap token: a caller
	// replacing a cycle must name the revision it believes is current.
	EventID         string `json:"event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`
	// Author is the signer of this revision, which need not be the root author
	// that fixed the stable coordinate.
	Author    string           `json:"author"`
	CreatedAt int64            `json:"created_at"`
	Cycle     protocol.CycleV1 `json:"cycle"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// Scope returns the canonical entity scope of the projected cycle.
func (r Revision) Scope() (string, error) { return r.Cycle.Scope() }

// ListQuery bounds a cycle listing.
//
// Scope is a team or repository coordinate rather than a free-text filter: a
// cycle belongs to exactly one scope, so a listing either names that scope or
// asks for the whole repository.
type ListQuery struct {
	Repository string `json:"repository"`
	Scope      string `json:"scope,omitempty"`
	// Phase restricts the listing to cycles in one derived phase at the
	// evaluation instant. It is empty for every phase.
	Phase protocol.CyclePhase `json:"phase,omitempty"`
	// IncludeClosed admits closed cycles. Closed cycles stay readable -- they
	// hold the velocity history -- so excluding them is a default rather than a
	// rule.
	IncludeClosed bool `json:"include_closed,omitempty"`
	Limit         int  `json:"limit,omitempty"`
}

// Evidence is what one cycle answer rests on. It is reported alongside every
// decision because "no cycle" and "the cycle may not have arrived yet" are
// different answers that a bare record cannot distinguish.
type Evidence struct {
	Generation string `json:"generation,omitempty"`
	// RecordCompleteness qualifies the cycle entity revision itself.
	RecordCompleteness indexstore.Completeness `json:"record_completeness"`
	// SequenceCompleteness qualifies the scope's sequence chain. A chain with a
	// gap, an unresolved predecessor, or two siblings claiming one number has no
	// authoritative order, even when each individual revision is settled.
	SequenceCompleteness indexstore.Completeness `json:"sequence_completeness"`
	// Reason qualifies the record itself; SequenceReason qualifies its place in
	// the chain. They are separate fields because both can hold at once -- a
	// revision waiting for its own predecessor can also sit behind a gap -- and
	// one field would have had to drop whichever it was told about second.
	Reason         indexstore.ReasonCode `json:"reason,omitempty"`
	SequenceReason indexstore.ReasonCode `json:"sequence_reason,omitempty"`
	Detail         string                `json:"detail,omitempty"`
}

// ResolutionDecision is the fail-closed outcome of one resolution. Absent,
// incomplete, and denied are three different answers and are never collapsed.
type ResolutionDecision struct {
	Resolution indexstore.AuthorizationResolution `json:"resolution"`
	Repository string                             `json:"repository"`
	Coordinate string                             `json:"coordinate,omitempty"`
	Found      bool                               `json:"found"`
	// Cycle is the resolved payload. It is meaningful only when the decision
	// allowed.
	Cycle protocol.CycleV1 `json:"cycle"`
	// EventID is the revision the payload came from, and Author/CreatedAt are
	// that revision's own signing facts. They travel with the decision because a
	// reader rendering a resolved cycle needs the same provenance a listing
	// shows, and reconstructing it from the payload would report zero.
	EventID         string `json:"event_id,omitempty"`
	PreviousEventID string `json:"previous_event_id,omitempty"`
	Author          string `json:"author,omitempty"`
	CreatedAt       int64  `json:"created_at,omitempty"`
	// Phase is the derived phase at the evaluation instant the resolver used.
	Phase    protocol.CyclePhase `json:"phase,omitempty"`
	Evidence Evidence            `json:"evidence"`
}

// Complete reports whether both halves of the evidence are settled. A caller
// that must not act on qualified data asks this rather than reading the two
// completeness values apart, so neither can be checked and the other forgotten.
func (d ResolutionDecision) Complete() bool {
	return d.Evidence.RecordCompleteness == indexstore.CompletenessComplete &&
		d.Evidence.SequenceCompleteness == indexstore.CompletenessComplete
}

// Reason codes specific to cycles. They alias the shared indexstore vocabulary
// rather than restating it: the indexer writes these codes into projection rows
// and this package reads them back, so two spellings of one code would be two
// spellings of one fact.
const (
	// ReasonCycleAbsent is a decided no: the repository has been indexed and
	// holds no such cycle.
	ReasonCycleAbsent = indexstore.ReasonCycleAbsent
	// ReasonCycleIdentityConflict marks a stable coordinate claimed by more than
	// one root revision. The nonwinning roots are retained, so the conflict is
	// reported rather than silently resolved out of view.
	ReasonCycleIdentityConflict = indexstore.ReasonCycleIdentityConflict
	// ReasonCycleSequenceConflict marks two or more eligible cycles claiming the
	// same sequence in one scope. Neither is authoritative, because the loser is
	// an equally signed statement.
	ReasonCycleSequenceConflict = indexstore.ReasonCycleSequenceConflict
	// ReasonCycleSequenceGap marks a chain whose pinned predecessor is not the
	// sequence immediately below.
	ReasonCycleSequenceGap = indexstore.ReasonCycleSequenceGap
	// ReasonCycleChainInvalid marks a pinned predecessor that resolves but whose
	// schedule, zone, or scope does not admit this successor.
	ReasonCycleChainInvalid = indexstore.ReasonCycleChainInvalid
	// ReasonCyclePredecessorUnresolved marks a predecessor pin naming a revision
	// this workspace has not observed.
	ReasonCyclePredecessorUnresolved = indexstore.ReasonCyclePredecessorUnresolved
	// ReasonCycleRevisionUnknown marks a pinned revision the workspace has not
	// retained.
	ReasonCycleRevisionUnknown = indexstore.ReasonCycleRevisionUnknown
	// ReasonCycleClosed marks a mutation refused because its cycle is closed.
	// Closing is terminal, so this is a decided no.
	ReasonCycleClosed = indexstore.ReasonCycleClosed
	// ReasonCycleRolloverIncomplete marks a rollover whose prepared group has not
	// been fully published. The transition is neither done nor abandoned, so
	// reads that depend on it are qualified rather than answered.
	ReasonCycleRolloverIncomplete = indexstore.ReasonCycleRolloverIncomplete
)
