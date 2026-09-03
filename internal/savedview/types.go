// Package savedview is the reference implementation of manifest.saved-view.v1
// evaluation.
//
// It is deliberately pure: it imports the protocol contract and the lexical
// tokenizer and nothing else. No index, no SQL, no store, no service. That is
// the whole point -- a saved view is signed state a relay-direct client must be
// able to answer for itself, so the semantics have to live somewhere a browser
// port can be proven equal to, not inside a query planner. Every optimization
// added later (SQL compilation, FTS candidates, cached projections) is required
// to agree with this package; where it cannot, it must fall back to it.
//
// Nothing here reads a clock, a file, or the network. An evaluation is a pure
// function of (view revision, fact snapshot, evaluation instant), which is what
// makes its evidence digest reproducible across processes and languages.
package savedview

import (
	"errors"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

// SchemaEvaluationEvidenceV1 names the evidence envelope an evaluation emits.
const SchemaEvaluationEvidenceV1 = "manifest.view-evaluation.v1"

// ErrIncompleteEvidence is returned when a run cannot be proven exhaustive and
// the caller did not ask for a qualified answer. A saved view that quietly
// returned a subset would be indistinguishable from one whose predicate simply
// matched fewer tasks.
var ErrIncompleteEvidence = errors.New("saved view evaluation evidence is incomplete")

// Truth is a three-valued logic value. Unknown means the facts in hand cannot
// settle the question -- an unindexed task, an incomplete graph, undecryptable
// text -- and is never the same as false.
type Truth uint8

const (
	False Truth = iota
	True
	Unknown
)

func (t Truth) String() string {
	switch t {
	case False:
		return "false"
	case True:
		return "true"
	default:
		return "unknown"
	}
}

// TaskFact is one task as the evaluator sees it: its canonical materialized
// state, its canonical lexical document, and the proof of how complete both are.
type TaskFact struct {
	TaskID string               `json:"task_id"`
	State  protocol.TaskStateV3 `json:"state"`
	// Document is the canonical search document built by internal/search from
	// this task's text and comments. An evaluator never tokenizes on its own.
	Document search.Document `json:"document"`
	// TextComplete is false when the task's text could not be fully read --
	// most importantly when part of it is encrypted and this reader holds no
	// key. Full-text predicates are then unknown for this task rather than
	// false, because "I cannot read it" is not "it does not say that".
	TextComplete bool `json:"text_complete"`
	// Complete is false when the task's own projection is qualified. Every
	// predicate over such a task is unknown: a field that may still change is
	// not evidence.
	Complete           bool   `json:"complete"`
	IncompleteReason   string `json:"incomplete_reason,omitempty"`
	ProjectionRevision string `json:"projection_revision,omitempty"`
	FrontierDigest     string `json:"frontier_digest,omitempty"`
}

// ScopeFacts is the projection of one entity family -- projects, cycles, or
// teams -- as known to this generation.
//
// Membership is never read from here: a task belongs to a project, a cycle, or a
// team by its own signed state, and there is exactly one copy of that fact. What
// these facts settle is whether the run may call itself complete: a view that
// filters, sorts, or groups by a family whose projection is qualified produces
// proven matches under a qualified presentation, and says so.
type ScopeFacts struct {
	Complete bool   `json:"complete"`
	Reason   string `json:"reason,omitempty"`
	// Coordinates is the sorted unique set of coordinates this generation knows
	// in the family.
	Coordinates []string `json:"coordinates,omitempty"`
}

// GraphEdgeFact is one dependency edge, already normalized to the frozen
// relation vocabulary and target classification.
type GraphEdgeFact struct {
	SourceTaskID string                     `json:"source_task_id"`
	Relation     protocol.ViewGraphRelation `json:"relation"`
	Target       string                     `json:"target"`
	// TargetIsTask distinguishes a local task from an external coordinate. An
	// external target is a leaf: nothing continues through it.
	TargetIsTask bool `json:"target_is_task"`
}

// GraphFacts is one generation-pinned dependency snapshot. Incompleteness here
// makes graph predicates unknown; it never makes them false, because a missing
// edge is exactly the edge that would have matched.
type GraphFacts struct {
	Complete bool            `json:"complete"`
	Reason   string          `json:"reason,omitempty"`
	Edges    []GraphEdgeFact `json:"edges,omitempty"`
}

// FactSnapshot is everything one evaluation is allowed to read. It is pinned to
// one repository and one generation: mixing two generations mid-run would
// produce an answer that was never true at any instant.
type FactSnapshot struct {
	Repository   string     `json:"repository"`
	GenerationID string     `json:"generation_id"`
	Tasks        []TaskFact `json:"tasks"`
	Projects     ScopeFacts `json:"projects"`
	Cycles       ScopeFacts `json:"cycles"`
	Teams        ScopeFacts `json:"teams"`
	Graph        GraphFacts `json:"graph"`
	// OpenGaps names the coverage gaps still open in this generation. A single
	// open gap qualifies the whole run: a task that has not arrived cannot be
	// shown to be absent from a view.
	OpenGaps []string `json:"open_gaps,omitempty"`
}

// EvaluationInput is one complete, self-contained question.
type EvaluationInput struct {
	View protocol.SavedViewV1 `json:"view"`
	// ViewEventID is the exact revision being evaluated. Evidence that did not
	// name it would not say which question was answered.
	ViewEventID string       `json:"view_event_id"`
	Facts       FactSnapshot `json:"facts"`
	// EvaluatedAt is the explicit evaluation instant in whole Unix seconds. It
	// is supplied rather than read from a clock so that a rerun, a replay, and
	// a client-side port all resolve "due this week" identically.
	EvaluatedAt int64 `json:"evaluated_at"`
}

// EvaluationOptions are the caller's tolerances. They never change semantics.
type EvaluationOptions struct {
	// AllowIncomplete returns proven matches plus the sorted unknown task IDs
	// instead of refusing. The result is still labelled incomplete; it is never
	// presented as exhaustive.
	AllowIncomplete bool
	// Limit truncates the returned matches after ordering. Zero returns all.
	Limit int
}

// Match is one task that provably satisfies the filter.
type Match struct {
	TaskID string `json:"task_id"`
	// Score, MatchedFields, and Snippet are present only when the view asks
	// exactly one positive full-text question.
	Score         int64              `json:"score,omitempty"`
	MatchedFields []search.FieldName `json:"matched_fields,omitempty"`
	Snippet       string             `json:"snippet,omitempty"`
	// GroupKeys is the bucket or buckets this match belongs to under the view's
	// grouping. It is presentation metadata: it never changes membership.
	GroupKeys []string `json:"group_keys,omitempty"`
}

// Group is one grouping bucket in canonical order.
type Group struct {
	Key string `json:"key"`
	// Missing marks the bucket of matches with no value for the group field.
	// It always sorts last, in either direction, so "unassigned" does not move
	// when somebody flips the sort.
	Missing bool     `json:"missing,omitempty"`
	TaskIDs []string `json:"task_ids"`
}

// EvaluationEvidence is the reproducible proof of what was evaluated, against
// what, and how completely.
type EvaluationEvidence struct {
	Schema         string `json:"schema"`
	Repository     string `json:"repository"`
	GenerationID   string `json:"generation_id"`
	ViewCoordinate string `json:"view_coordinate"`
	ViewEventID    string `json:"view_event_id"`
	ViewDigest     string `json:"view_digest"`
	EvaluatedAt    int64  `json:"evaluated_at"`
	TimeZone       string `json:"time_zone"`
	TaskCount      int    `json:"task_count"`
	MatchCount     int    `json:"match_count"`
	UnknownCount   int    `json:"unknown_count"`
	Complete       bool   `json:"complete"`
	// IncompleteReasons is the sorted unique set of stable reason codes that
	// qualified this run.
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
	InputDigest       string   `json:"input_digest"`
	ResultDigest      string   `json:"result_digest"`
}

// EvaluationResult is the complete answer plus its evidence.
type EvaluationResult struct {
	Matches []Match `json:"matches"`
	Groups  []Group `json:"groups,omitempty"`
	// UnknownTaskIDs is the sorted set of tasks whose membership the supplied
	// facts could not settle. It is empty exactly when the run is complete.
	UnknownTaskIDs []string `json:"unknown_task_ids,omitempty"`
	// Truncated reports that Limit cut the ordered match list.
	Truncated bool               `json:"truncated,omitempty"`
	Evidence  EvaluationEvidence `json:"evidence"`
}

// Stable incomplete-evidence reason codes. They are part of the contract: a
// caller decides what to do about a qualified run by reading these, never by
// parsing a message.
const (
	ReasonTaskIncomplete    = "task-incomplete"
	ReasonTextIncomplete    = "text-incomplete"
	ReasonGraphIncomplete   = "graph-incomplete"
	ReasonProjectFacts      = "project-facts-incomplete"
	ReasonCycleFacts        = "cycle-facts-incomplete"
	ReasonTeamFacts         = "team-facts-incomplete"
	ReasonOpenCoverageGaps  = "open-coverage-gaps"
	ReasonGraphTargetUnseen = "graph-target-unseen"
	ReasonHierarchyCycle    = "hierarchy-cycle"
)
