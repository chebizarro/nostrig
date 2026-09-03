package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CycleKey is the logical identity of one cycle projection: the repository it
// is anchored in, the scope it is planned for, and its id.
//
// The key is the addressable identity minus the author, which is exactly the
// set of components a kind-30910 `d` value is built from. Two roots signed by
// different authors for one scope and id produce the same `d`, so a relay can
// only ever hold one of them; modelling them as two independent rows would let
// a workspace report a cycle as current that no relay could serve. They are
// competing roots of one row instead, and only the winner's coordinate resolves
// as canonical.
//
// Repository is carried alongside Scope rather than derived from it because a
// team scope is a kind-30910 coordinate whose anchor repository needs two
// lookups to recover, and every generation-scoped read is keyed by repository.
type CycleKey struct {
	Repository string `json:"repository"`
	Scope      string `json:"scope"`
	ID         string `json:"id"`
}

// CycleKeyForCoordinate derives the projection key a stable cycle coordinate
// resolves under.
func CycleKeyForCoordinate(coordinate string) (CycleKey, error) {
	scope, repository, _, id, err := protocol.ParseCycleCoordinate(coordinate)
	if err != nil {
		return CycleKey{}, err
	}
	return CycleKey{Repository: repository, Scope: scope, ID: id}, nil
}

// CycleRecord is the generation-scoped projection of one caller-signed cycle
// entity revision.
//
// The typed cycle and its canonical JSON are both retained: the typed form is
// what the mutation and query paths read, and the canonical bytes are what a
// digest and an equality check are taken over.
type CycleRecord struct {
	Key                  CycleKey         `json:"key"`
	Coordinate           string           `json:"coordinate"`
	ProjectionGeneration string           `json:"projection_generation"`
	Cycle                protocol.CycleV1 `json:"cycle"`
	CycleJSON            json.RawMessage  `json:"cycle_json"`
	EventID              string           `json:"event_id"`
	PreviousEventID      string           `json:"previous_event_id,omitempty"`
	Author               string           `json:"author"`
	CreatedAt            int64            `json:"created_at"`
	Policy               string           `json:"policy"`
	PolicyEventID        string           `json:"policy_event_id"`
	CanonicalDataDigest  string           `json:"canonical_data_digest"`
	// ChainReason records why the scope's sequence chain does not admit this
	// cycle, separately from Reason. A revision can be a perfectly good
	// successor of its own predecessor revision and still sit behind a gap in
	// its scope's numbering, and an operator needs to be told which one it is.
	ChainReason                     ReasonCode   `json:"chain_reason,omitempty"`
	AuthorizationEvidenceCoordinate string       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness `json:"completeness"`
	Reason                          ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest                string       `json:"projection_digest"`
	RowRevision                     uint64       `json:"row_revision"`
}

// Closed reports whether the projected revision terminates its cycle.
func (r CycleRecord) Closed() bool { return r.Cycle.Closed() }

// CycleQuery selects projected cycles or retained revisions. An empty
// Coordinate lists every cycle in the repository; an exact EventID selects one
// retained revision rather than the current projection.
//
// Phase is deliberately not a query field. A phase is derived by converting an
// evaluation instant into the cycle's own signed time zone, which the store
// cannot do in SQL without embedding a zone database in the query planner; it
// is applied by the resolver, over rows this query returns.
type CycleQuery struct {
	Repository string `json:"repository"`
	// Scope restricts to one team or repository scope. It is the entity's own
	// address, so a listing either names one scope or asks for the repository.
	Scope      string `json:"scope,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	// IncludeClosed admits closed cycles. Closed cycles stay readable -- they
	// hold the velocity history -- so excluding them is a default rather than a
	// rule.
	IncludeClosed bool `json:"include_closed,omitempty"`
	Limit         int  `json:"limit,omitempty"`
}

// CanonicalCycleRecord validates and normalizes one cycle row. The typed cycle,
// its canonical JSON, the stable coordinate, and the projection key must all
// describe the same cycle; a row that disagrees with itself is refused rather
// than stored.
func CanonicalCycleRecord(input CycleRecord) (CycleRecord, error) {
	out := input
	canonical, err := protocol.CanonicalCycleV1(input.Cycle)
	if err != nil {
		return CycleRecord{}, err
	}
	key, err := CycleKeyForCoordinate(canonical.CycleCoordinate)
	if err != nil {
		return CycleRecord{}, err
	}
	if key != input.Key {
		return CycleRecord{}, fmt.Errorf("cycle identity does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return CycleRecord{}, fmt.Errorf("cycle repository does not match projection key")
	}
	scope, err := canonical.Scope()
	if err != nil {
		return CycleRecord{}, err
	}
	if scope != input.Key.Scope {
		return CycleRecord{}, fmt.Errorf("cycle scope does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.CycleCoordinate {
		return CycleRecord{}, fmt.Errorf("cycle coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.CycleCoordinate
	if !lowerHexEventID(input.EventID) {
		return CycleRecord{}, fmt.Errorf("cycle event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return CycleRecord{}, fmt.Errorf("cycle previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return CycleRecord{}, fmt.Errorf("cycle policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return CycleRecord{}, fmt.Errorf("cycle policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Cycle = canonical
	if out.CycleJSON, err = canonicalPayloadJSON(canonical, input.CycleJSON, "cycle"); err != nil {
		return CycleRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.CycleJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	predecessor := ""
	if canonical.PredecessorCycle != "" {
		predecessor = canonical.PredecessorCycle + "@" + canonical.PredecessorEventID
	}
	out.ProjectionDigest = teamPolicyDigest("cycle", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"action=" + string(out.Cycle.Action),
			"sequence=" + fmt.Sprintf("%d", out.Cycle.Sequence),
			"predecessor=" + predecessor,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
			"chain=" + string(out.ChainReason),
		})
	return out, nil
}

// Clone returns a defensive copy. Callers of a read transaction must never be
// able to mutate projected state through a returned slice or pointer.
func (r CycleRecord) Clone() CycleRecord {
	out := r
	out.CycleJSON = append(json.RawMessage(nil), r.CycleJSON...)
	out.Cycle = cloneCycle(r.Cycle)
	return out
}

// cloneCycle deep-copies the optional structures a cycle payload carries. They
// are pointers so that "absent" and "zero" stay distinguishable on the wire,
// which means a shallow copy would hand a reader a shared close snapshot.
func cloneCycle(in protocol.CycleV1) protocol.CycleV1 {
	out := in
	out.CapacityPoints = cloneInt32(in.CapacityPoints)
	out.ScopeTargetTasks = cloneInt32(in.ScopeTargetTasks)
	out.ScopeTargetPoints = cloneInt32(in.ScopeTargetPoints)
	if in.RolloverIntent != nil {
		intent := *in.RolloverIntent
		out.RolloverIntent = &intent
	}
	if in.CloseSnapshot != nil {
		snapshot := *in.CloseSnapshot
		snapshot.TaskFacts = cloneCycleTaskFacts(in.CloseSnapshot.TaskFacts)
		snapshot.Exclusions = append([]protocol.CycleExclusionCountV1(nil), in.CloseSnapshot.Exclusions...)
		snapshot.EvidenceFrontier = append([]string(nil), in.CloseSnapshot.EvidenceFrontier...)
		snapshot.InitialScope = cloneCycleAggregate(in.CloseSnapshot.InitialScope)
		snapshot.FinalScope = cloneCycleAggregate(in.CloseSnapshot.FinalScope)
		snapshot.CompletedScope = cloneCycleAggregate(in.CloseSnapshot.CompletedScope)
		if in.CloseSnapshot.RolloverResult != nil {
			result := *in.CloseSnapshot.RolloverResult
			result.MovedTaskIDs = append([]string(nil), in.CloseSnapshot.RolloverResult.MovedTaskIDs...)
			snapshot.RolloverResult = &result
		}
		out.CloseSnapshot = &snapshot
	}
	return out
}

func cloneCycleTaskFacts(in []protocol.CycleTaskFactV1) []protocol.CycleTaskFactV1 {
	if in == nil {
		return nil
	}
	out := make([]protocol.CycleTaskFactV1, len(in))
	for index, fact := range in {
		out[index] = fact
		out[index].InitialEstimate = cloneInt32(fact.InitialEstimate)
		out[index].FinalEstimate = cloneInt32(fact.FinalEstimate)
	}
	return out
}

func cloneCycleAggregate(in protocol.CycleScopeAggregateV1) protocol.CycleScopeAggregateV1 {
	out := in
	out.Categories = append([]protocol.CycleCategoryCountV1(nil), in.Categories...)
	return out
}
