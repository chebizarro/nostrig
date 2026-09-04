package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// SchemaCycleStartScopeV1 is the start-instant companion to a close snapshot.
//
// It is a schema of its own, and deliberately not a set of new fields on
// manifest.cycle.v1. §5.3.3 measures every aggregate a close signs at one
// cutoff and says so in the contract, so a workspace that started populating
// `member_at_start` inside a close snapshot would be publishing a different
// measurement under a schema whose readers were promised the old one. The
// section names this extension and requires it to arrive under a new name; this
// is that name.
const SchemaCycleStartScopeV1 = "manifest.cycle-start-scope.v1"

// CycleStartTaskFactV1 is the per-task evidence that a task was, or was not, in
// a cycle at the instant that cycle began.
//
// The membership answer is a replay result rather than a stored flag: a task's
// cycle_id is its own mutable scalar, so "was this task a member on day one" can
// only be answered by re-deriving the task from its retained operations up to
// the start instant. StartEventID names the exact signed operation that put it
// there, so the answer is checkable rather than asserted.
type CycleStartTaskFactV1 struct {
	TaskID string `json:"task_id"`

	MemberAtStart bool `json:"member_at_start"`
	MemberAtClose bool `json:"member_at_close,omitempty"`

	// StartCategory and StartEstimate are the task as it stood at the start
	// instant, not as it stands now. A task sized after the cycle began
	// contributed no points to the scope the team actually committed to.
	StartCategory StatusCategory `json:"start_category,omitempty"`
	StartEstimate *int32         `json:"start_estimate,omitempty"`

	// StartEventID is the last signed operation applied to the task at or
	// before the start instant, and StartFrontierDigest pins the causal
	// position it was read at. Together they are what makes a start-instant
	// figure reproducible by any reader holding the same events.
	StartEventID        string `json:"start_event_id,omitempty"`
	StartFrontierDigest string `json:"start_frontier_digest,omitempty"`

	// DepartedEventID names the signed operation that took a start member out
	// of the cycle before it closed. It is the fact the close snapshot cannot
	// carry: at the close cutoff this task is simply not a member, and nothing
	// in the closed record says it ever was.
	DepartedEventID string `json:"departed_event_id,omitempty"`
}

// CycleStartScopeV1 records what one cycle held at the instant it began.
//
// A close snapshot answers "what did this cycle hold when it closed". This
// answers "what did it hold on day one", which is a different question and, for
// velocity, the one that supplies the denominator: work committed at the start
// and moved out mid-cycle is invisible to a close-cutoff reading, and a team
// measuring itself against a denominator that quietly shrinks whenever work is
// descoped is measuring nothing.
//
// It is derived, never asserted. Every fact names the operation it was replayed
// to and the frontier it was read at, so a reader holding the same events
// recomputes the same numbers -- the same property §5.3.3 requires of a close.
type CycleStartScopeV1 struct {
	Schema          string `json:"schema"`
	Repository      string `json:"repository"`
	CycleCoordinate string `json:"cycle_coordinate"`
	// CycleEventID is the exact cycle revision this reading was derived
	// against -- for a close, the revision being closed. It is an event that
	// already exists rather than the terminal revision being produced, because
	// a reading cannot pin an event that has not been signed yet, and a start
	// scope with no revision to attach to would measure a timebox nobody can
	// identify.
	CycleEventID string `json:"cycle_event_id"`
	// StartInstant is the cycle's own start date resolved in its own time zone.
	// It is carried rather than recomputed so a reader can see exactly which
	// instant the replay stopped at without re-resolving a zone database.
	StartInstant int64 `json:"start_instant"`
	// EvidenceGeneration is provenance, exactly as it is in a close snapshot: it
	// names a local projection, and it is deliberately outside facts_digest
	// because no two workspaces name their projections alike.
	EvidenceGeneration string `json:"evidence_generation"`

	TaskFacts []CycleStartTaskFactV1 `json:"task_facts,omitempty"`

	// StartScope is every task that was a member at the start instant, measured
	// as it stood then. DepartedScope is the subset that had left by the close.
	StartScope    CycleScopeAggregateV1 `json:"start_scope"`
	DepartedScope CycleScopeAggregateV1 `json:"departed_scope"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	FactsDigest            string   `json:"facts_digest"`
}

// CycleStartInstant resolves a cycle's start date in its own time zone.
//
// A cycle boundary is a working day rather than a moment -- a team that starts
// on Monday starts on its own Monday -- so the instant a replay stops at is
// midnight local to the cycle, not midnight UTC. Resolving it in one place
// means the membership replay and any reader checking it stop at the same
// instant.
func CycleStartInstant(payload CycleV1) (time.Time, error) {
	location, err := cycleLocation(payload.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	start, err := parseCycleDate(payload.StartDate)
	if err != nil {
		return time.Time{}, fmt.Errorf("start_date: %w", err)
	}
	return time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, location), nil
}

// CanonicalCycleStartScopeV1 enforces the record's shape, ordering, and internal
// agreement, and recomputes the digest over what it actually carries.
func CanonicalCycleStartScopeV1(in CycleStartScopeV1) (CycleStartScopeV1, error) {
	out := in
	if out.Schema == "" {
		out.Schema = SchemaCycleStartScopeV1
	}
	if out.Schema != SchemaCycleStartScopeV1 {
		return CycleStartScopeV1{}, fmt.Errorf("start scope schema must be %s", SchemaCycleStartScopeV1)
	}
	if _, repository, _, _, err := ParseCycleCoordinate(out.CycleCoordinate); err != nil {
		return CycleStartScopeV1{}, fmt.Errorf("start scope cycle_coordinate: %w", err)
	} else if out.Repository != "" && repository != out.Repository {
		return CycleStartScopeV1{}, fmt.Errorf("start scope cycle_coordinate names a different repository than the record")
	} else if out.Repository == "" {
		out.Repository = repository
	}
	if !lowerHexID(out.CycleEventID) {
		return CycleStartScopeV1{}, fmt.Errorf("start scope cycle_event_id must be a lowercase event ID")
	}
	if out.StartInstant <= 0 {
		return CycleStartScopeV1{}, fmt.Errorf("start scope start_instant must be a positive Unix timestamp")
	}
	if !validIdentifier(out.EvidenceGeneration) {
		return CycleStartScopeV1{}, fmt.Errorf("start scope evidence_generation is required")
	}
	facts, err := canonicalCycleStartTaskFacts(out.TaskFacts)
	if err != nil {
		return CycleStartScopeV1{}, err
	}
	out.TaskFacts = facts
	for name, aggregate := range map[string]CycleScopeAggregateV1{
		"start_scope": out.StartScope, "departed_scope": out.DepartedScope,
	} {
		if err := validateCycleAggregate(name, aggregate); err != nil {
			return CycleStartScopeV1{}, err
		}
	}
	if len(out.EvidenceFrontier) > MaxCycleEvidenceFrontier || !sortedUniqueHexIDs(out.EvidenceFrontier) {
		return CycleStartScopeV1{}, fmt.Errorf("start scope evidence_frontier must be at most %d sorted unique event IDs", MaxCycleEvidenceFrontier)
	}
	if len(out.EvidenceFrontier) == 0 {
		out.EvidenceFrontier = nil
	}
	out.EvidenceFrontierDigest = FrontierDigest(out.EvidenceFrontier)
	digest, err := CycleStartScopeFactsDigest(out)
	if err != nil {
		return CycleStartScopeV1{}, err
	}
	out.FactsDigest = digest
	return out, nil
}

func canonicalCycleStartTaskFacts(input []CycleStartTaskFactV1) ([]CycleStartTaskFactV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCycleTaskFacts {
		return nil, fmt.Errorf("start scope task_facts must contain at most %d entries", MaxCycleTaskFacts)
	}
	facts := append([]CycleStartTaskFactV1(nil), input...)
	sort.SliceStable(facts, func(i, j int) bool { return facts[i].TaskID < facts[j].TaskID })
	for index, fact := range facts {
		if !validIdentifier(fact.TaskID) {
			return nil, fmt.Errorf("start scope task_facts contains an invalid task_id")
		}
		if index > 0 && facts[index-1].TaskID == fact.TaskID {
			return nil, fmt.Errorf("start scope task_facts repeats task %q", fact.TaskID)
		}
		// The record enumerates the cycle's start membership, so a fact that
		// denies membership at the start instant is describing a task this
		// record has no business carrying. Keeping it would let a writer pad
		// the evidence with tasks that were never committed to.
		if !fact.MemberAtStart {
			return nil, fmt.Errorf("start scope task_facts %q is not a member at start", fact.TaskID)
		}
		if fact.MemberAtClose && fact.DepartedEventID != "" {
			return nil, fmt.Errorf("start scope task_facts %q is both a member at close and departed", fact.TaskID)
		}
		for name, value := range map[string]string{
			"start_event_id": fact.StartEventID, "start_frontier_digest": fact.StartFrontierDigest,
			"departed_event_id": fact.DepartedEventID,
		} {
			if value != "" && !lowerHexID(value) {
				return nil, fmt.Errorf("start scope task_facts %q %s must be a lowercase digest or event ID", fact.TaskID, name)
			}
		}
		if fact.StartCategory != "" && !fact.StartCategory.Valid() {
			return nil, fmt.Errorf("start scope task_facts %q start_category is not a fixed status category", fact.TaskID)
		}
		if fact.StartEstimate != nil && (*fact.StartEstimate < 0 || *fact.StartEstimate > MaxCycleCapacityPoints) {
			return nil, fmt.Errorf("start scope task_facts %q start_estimate must be between 0 and %d", fact.TaskID, MaxCycleCapacityPoints)
		}
	}
	return facts, nil
}

// CycleStartScopeFactsDigest covers the canonical facts, both aggregates, and
// the evidence frontier.
//
// It excludes evidence_generation for the same reason a close snapshot's digest
// does: a generation identifier names a local projection and two workspaces
// holding the identical corpus never name theirs alike, so a digest covering it
// would be a digest nobody could agree on. It also excludes the digest field
// itself. Everything a reader is asked to check is content derived from events.
func CycleStartScopeFactsDigest(record CycleStartScopeV1) (string, error) {
	payload := struct {
		Cycle      string                  `json:"cycle"`
		Revision   string                  `json:"revision"`
		Start      int64                   `json:"start_instant"`
		Facts      []CycleStartTaskFactV1  `json:"facts"`
		Aggregates []CycleScopeAggregateV1 `json:"aggregates"`
		Frontier   []string                `json:"frontier"`
	}{
		Cycle: record.CycleCoordinate, Revision: record.CycleEventID, Start: record.StartInstant,
		Facts:      record.TaskFacts,
		Aggregates: []CycleScopeAggregateV1{record.StartScope, record.DepartedScope},
		Frontier:   record.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}
