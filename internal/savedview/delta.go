package savedview

import (
	"errors"
	"fmt"
	"sort"
)

// SchemaMembershipDeltaV1 names the membership-delta evidence envelope.
//
// This artifact is evidence and nothing else. It says which tasks entered a
// view's answer and which left it between two states of the world, and it is
// deliberately incapable of saying anything about what should happen next:
// there is no recipient in it, no channel, no schedule, no delivery status, and
// no cursor. The notification workstream consumes this and decides all of that.
// Keeping the two apart is what lets a delta be recomputed from scratch and
// compared byte for byte -- which is the only way to check a notification was
// justified after the fact.
const SchemaMembershipDeltaV1 = "manifest.view-membership-delta.v1"

// ErrDeltaInputsMismatched reports two sides that are not two states of one
// question. It is deliberately distinct from incomplete evidence: a caller can
// retry an incomplete delta once the index settles, but a mismatched one is a
// programming error that retrying will never fix.
var ErrDeltaInputsMismatched = errors.New("membership delta sides do not describe one view revision")

// MembershipSide is one evaluated state of the world, described by the evidence
// that makes it reproducible rather than by the answer it produced.
type MembershipSide struct {
	GenerationID string `json:"generation_id"`
	EvaluatedAt  int64  `json:"evaluated_at"`
	InputDigest  string `json:"input_digest"`
	ResultDigest string `json:"result_digest"`
	TaskCount    int    `json:"task_count"`
	MatchCount   int    `json:"match_count"`
}

// MembershipDelta is the frozen entering/leaving evidence for one view revision
// between two evaluated states.
type MembershipDelta struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// ViewCoordinate and ViewEventID pin one exact revision. Both sides carry
	// the same one: a view that was edited in between asks a different question,
	// and the difference between two answers to two questions is not a delta.
	ViewCoordinate string `json:"view_coordinate"`
	ViewEventID    string `json:"view_event_id"`
	ViewDigest     string `json:"view_digest"`
	TimeZone       string `json:"time_zone"`

	From MembershipSide `json:"from"`
	To   MembershipSide `json:"to"`

	// Entered and Left are sorted task IDs. Unchanged is a count rather than a
	// list because a consumer acts on the transitions; carrying the whole stable
	// membership would make the evidence grow with the repository instead of
	// with what happened.
	Entered   []string `json:"entered"`
	Left      []string `json:"left"`
	Unchanged int      `json:"unchanged"`

	// Digest is the lowercase SHA-256 of this artifact's canonical JSON with
	// Digest itself empty. Two deltas with one digest are the same statement,
	// which is what makes a recomputed delta checkable against a stored one.
	Digest string `json:"digest"`
}

// Empty reports whether nothing entered or left. An empty delta is still a
// statement -- "this view did not change between these two states" -- so it is
// returned rather than treated as an absence.
func (d MembershipDelta) Empty() bool { return len(d.Entered) == 0 && len(d.Left) == 0 }

// EvaluateMembershipDelta answers which tasks entered and left one view's
// membership between two states of the world.
//
// It evaluates both sides itself rather than accepting two results a caller
// computed, because the guarantee that matters is that both were decided by the
// same rules: a delta assembled from one exhaustive answer and one qualified
// one would name entering tasks that were merely unknown before.
//
// Incompleteness fails closed on both sides. A view whose membership could not
// be settled has no honest delta at all: "this task entered" and "this task was
// unreadable last time" are different facts, and a consumer that acted on the
// first when the second was true would notify somebody about nothing.
func EvaluateMembershipDelta(from, to EvaluationInput) (MembershipDelta, error) {
	canonicalFrom, err := CanonicalEvaluationInput(from)
	if err != nil {
		return MembershipDelta{}, err
	}
	canonicalTo, err := CanonicalEvaluationInput(to)
	if err != nil {
		return MembershipDelta{}, err
	}
	if err := requireOneQuestion(canonicalFrom, canonicalTo); err != nil {
		return MembershipDelta{}, err
	}

	// Neither side may be paged. A page is an ordered prefix of an answer, and
	// the difference between two prefixes is not the difference between two
	// memberships.
	options := EvaluationOptions{}
	before, err := Evaluate(canonicalFrom, options)
	if err != nil {
		return MembershipDelta{}, fmt.Errorf("membership delta from-side: %w", err)
	}
	after, err := Evaluate(canonicalTo, options)
	if err != nil {
		return MembershipDelta{}, fmt.Errorf("membership delta to-side: %w", err)
	}

	previous := matchSet(before)
	current := matchSet(after)
	delta := MembershipDelta{
		Schema: SchemaMembershipDeltaV1, Repository: canonicalTo.View.Repository,
		ViewCoordinate: canonicalTo.View.ViewCoordinate, ViewEventID: canonicalTo.ViewEventID,
		ViewDigest: after.Evidence.ViewDigest, TimeZone: canonicalTo.View.TimeZone,
		From: sideFrom(before), To: sideFrom(after),
	}
	for id := range current {
		if _, held := previous[id]; !held {
			delta.Entered = append(delta.Entered, id)
			continue
		}
		delta.Unchanged++
	}
	for id := range previous {
		if _, held := current[id]; !held {
			delta.Left = append(delta.Left, id)
		}
	}
	sort.Strings(delta.Entered)
	sort.Strings(delta.Left)

	digest, err := digestJSON(delta)
	if err != nil {
		return MembershipDelta{}, err
	}
	delta.Digest = digest
	return delta, nil
}

// requireOneQuestion proves the two sides are two states of one view revision.
func requireOneQuestion(from, to EvaluationInput) error {
	if from.View.Repository != to.View.Repository {
		return fmt.Errorf("%w: repositories %s and %s", ErrDeltaInputsMismatched, from.View.Repository, to.View.Repository)
	}
	if from.Facts.Repository != from.View.Repository || to.Facts.Repository != to.View.Repository {
		return fmt.Errorf("%w: facts are for another repository", ErrDeltaInputsMismatched)
	}
	if from.View.ViewCoordinate != to.View.ViewCoordinate {
		return fmt.Errorf("%w: coordinates %s and %s", ErrDeltaInputsMismatched, from.View.ViewCoordinate, to.View.ViewCoordinate)
	}
	if from.ViewEventID != to.ViewEventID || from.ViewEventID == "" {
		// A revised view is a different question. Reporting the difference
		// between its old and new answers as a membership change would blame
		// tasks for an edit somebody made to the filter.
		return fmt.Errorf("%w: revisions %q and %q", ErrDeltaInputsMismatched, from.ViewEventID, to.ViewEventID)
	}
	fromDigest, err := savedViewDigest(from)
	if err != nil {
		return err
	}
	toDigest, err := savedViewDigest(to)
	if err != nil {
		return err
	}
	if fromDigest != toDigest {
		// One revision, two payloads: somebody handed this two different views
		// under one event ID.
		return fmt.Errorf("%w: one revision carries two payloads", ErrDeltaInputsMismatched)
	}
	if to.EvaluatedAt < from.EvaluatedAt {
		// Time may stand still -- a delta between two generations at one instant
		// is meaningful -- but it may not run backwards, or every task that left
		// would be reported as having entered.
		return fmt.Errorf("%w: the to-side is evaluated before the from-side", ErrDeltaInputsMismatched)
	}
	return nil
}

func savedViewDigest(input EvaluationInput) (string, error) {
	return digestJSON(input.View)
}

func matchSet(result EvaluationResult) map[string]struct{} {
	out := make(map[string]struct{}, len(result.Matches))
	for _, match := range result.Matches {
		out[match.TaskID] = struct{}{}
	}
	return out
}

func sideFrom(result EvaluationResult) MembershipSide {
	return MembershipSide{
		GenerationID: result.Evidence.GenerationID, EvaluatedAt: result.Evidence.EvaluatedAt,
		InputDigest: result.Evidence.InputDigest, ResultDigest: result.Evidence.ResultDigest,
		TaskCount: result.Evidence.TaskCount, MatchCount: result.Evidence.MatchCount,
	}
}
