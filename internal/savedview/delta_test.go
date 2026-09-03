package savedview

import (
	"errors"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func deltaInput(t *testing.T, f fixture, view protocol.SavedViewV1, generation string, at int64, tasks []TaskFact) EvaluationInput {
	t.Helper()
	input := f.input(view, tasks)
	input.Facts.GenerationID = generation
	input.EvaluatedAt = at
	return input
}

// The delta is the difference between two answers to one question: what entered,
// what left, and the evidence that makes both sides reproducible.
func TestMembershipDeltaNamesEnteringAndLeavingTasks(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("todo"); v.Filter = &node })
	before := []TaskFact{
		task("t-1", nil),
		task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" }),
		task("t-3", nil),
	}
	after := []TaskFact{
		task("t-1", func(s *protocol.TaskStateV3) { s.Status = "done" }),
		task("t-2", nil),
		task("t-3", nil),
	}

	delta, err := EvaluateMembershipDelta(
		deltaInput(t, f, view, "gen-1", evaluatedAt, before),
		deltaInput(t, f, view, "gen-2", evaluatedAt+60, after),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delta.Entered, []string{"t-2"}) || !reflect.DeepEqual(delta.Left, []string{"t-1"}) {
		t.Fatalf("entered=%v left=%v", delta.Entered, delta.Left)
	}
	if delta.Unchanged != 1 {
		t.Fatalf("unchanged = %d, want the task that stayed", delta.Unchanged)
	}
	if delta.Schema != SchemaMembershipDeltaV1 || delta.ViewEventID == "" || len(delta.Digest) != 64 {
		t.Fatalf("delta envelope = %+v", delta)
	}
	if delta.From.GenerationID != "gen-1" || delta.To.GenerationID != "gen-2" {
		t.Fatalf("generations = %s -> %s", delta.From.GenerationID, delta.To.GenerationID)
	}
	// Each side carries the evidence a reader needs to recompute it, so a
	// consumer can check the delta rather than trusting it.
	if delta.From.ResultDigest == "" || delta.To.ResultDigest == "" || delta.From.ResultDigest == delta.To.ResultDigest {
		t.Fatalf("side digests = %q / %q", delta.From.ResultDigest, delta.To.ResultDigest)
	}

	// The artifact carries evidence and nothing else: there is no recipient,
	// channel, schedule, or delivery status anywhere in its shape. That is the
	// boundary with the notification workstream, expressed as a type.
	for _, field := range reflect.VisibleFields(reflect.TypeOf(delta)) {
		switch field.Name {
		case "Schema", "Repository", "ViewCoordinate", "ViewEventID", "ViewDigest", "TimeZone",
			"From", "To", "Entered", "Left", "Unchanged", "Digest":
		default:
			t.Fatalf("the delta artifact grew a %q field; delivery concerns belong to its consumer", field.Name)
		}
	}
}

// Two runs of one delta are one statement: the digest is stable across
// recomputation and independent of the order the facts were assembled in.
func TestMembershipDeltaIsDeterministic(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("todo"); v.Filter = &node })
	before := []TaskFact{task("t-1", nil), task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" })}
	after := []TaskFact{task("t-1", func(s *protocol.TaskStateV3) { s.Status = "done" }), task("t-2", nil)}

	first, err := EvaluateMembershipDelta(
		deltaInput(t, f, view, "gen-1", evaluatedAt, before),
		deltaInput(t, f, view, "gen-2", evaluatedAt, after),
	)
	if err != nil {
		t.Fatal(err)
	}
	// The same question, recomputed from facts handed over in the opposite
	// order, is the same answer down to the digest.
	second, err := EvaluateMembershipDelta(
		deltaInput(t, f, view, "gen-1", evaluatedAt, []TaskFact{before[1], before[0]}),
		deltaInput(t, f, view, "gen-2", evaluatedAt, []TaskFact{after[1], after[0]}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("two computations of one delta disagree")
	}
	if first.Digest != second.Digest {
		t.Fatal("the delta digest depends on fact arrival order")
	}
}

// A view that did not change still produces a delta. "Nothing entered or left"
// is a statement a consumer needs, not an absence.
func TestUnchangedMembershipProducesAnEmptyDelta(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("todo"); v.Filter = &node })
	tasks := []TaskFact{task("t-1", nil), task("t-2", func(s *protocol.TaskStateV3) { s.Status = "done" })}
	delta, err := EvaluateMembershipDelta(
		deltaInput(t, f, view, "gen-1", evaluatedAt, tasks),
		deltaInput(t, f, view, "gen-2", evaluatedAt, tasks),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !delta.Empty() || delta.Unchanged != 1 || delta.Digest == "" {
		t.Fatalf("empty delta = %+v", delta)
	}
}

// A relative date can change membership with no index change at all, so the two
// sides carry their own instants and a delta across midnight is expressible.
func TestMembershipDeltaAcrossAnEvaluationInstant(t *testing.T) {
	f := newFixture(t)
	from, to := int32(0), int32(1)
	view := f.view(t, func(v *protocol.SavedViewV1) {
		node := predicate(protocol.ViewPredicateV1{
			Field: protocol.ViewFieldDueAt, Operator: protocol.ViewOperatorRange,
			From: &protocol.ViewDateBoundV1{RelativeDays: &from},
			To:   &protocol.ViewDateBoundV1{RelativeDays: &to},
		})
		v.Filter = &node
	})
	// Due inside the local day the from-side evaluates in, and outside the one
	// the to-side evaluates in a day later.
	tasks := []TaskFact{task("t-1", func(s *protocol.TaskStateV3) { value := int64(1_772_960_400); s.DueAt = &value })}
	delta, err := EvaluateMembershipDelta(
		deltaInput(t, f, view, "gen-1", evaluatedAt, tasks),
		deltaInput(t, f, view, "gen-1", evaluatedAt+86_400, tasks),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delta.Left, []string{"t-1"}) || len(delta.Entered) != 0 {
		t.Fatalf("entered=%v left=%v", delta.Entered, delta.Left)
	}
}

// Every way the two sides could fail to be two states of one question is a
// refusal, and unsettled evidence on either side is a refusal too: a consumer
// of this artifact notifies people.
func TestMembershipDeltaFailsClosed(t *testing.T) {
	f := newFixture(t)
	view := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("todo"); v.Filter = &node })
	tasks := []TaskFact{task("t-1", nil)}

	t.Run("a revised view is a different question", func(t *testing.T) {
		other := f.view(t, func(v *protocol.SavedViewV1) { node := statusIn("done"); v.Filter = &node })
		_, err := EvaluateMembershipDelta(
			deltaInput(t, f, view, "gen-1", evaluatedAt, tasks),
			deltaInput(t, f, other, "gen-2", evaluatedAt, tasks),
		)
		if !errors.Is(err, ErrDeltaInputsMismatched) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("two payloads under one revision", func(t *testing.T) {
		renamed := view
		renamed.Name = "Renamed"
		canonical, err := protocol.CanonicalSavedViewV1(renamed)
		if err != nil {
			t.Fatal(err)
		}
		_, err = EvaluateMembershipDelta(
			deltaInput(t, f, view, "gen-1", evaluatedAt, tasks),
			deltaInput(t, f, canonical, "gen-2", evaluatedAt, tasks),
		)
		if !errors.Is(err, ErrDeltaInputsMismatched) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("time may not run backwards", func(t *testing.T) {
		_, err := EvaluateMembershipDelta(
			deltaInput(t, f, view, "gen-1", evaluatedAt+60, tasks),
			deltaInput(t, f, view, "gen-2", evaluatedAt, tasks),
		)
		if !errors.Is(err, ErrDeltaInputsMismatched) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an unnamed revision", func(t *testing.T) {
		from := deltaInput(t, f, view, "gen-1", evaluatedAt, tasks)
		to := deltaInput(t, f, view, "gen-2", evaluatedAt, tasks)
		from.ViewEventID, to.ViewEventID = "", ""
		if _, err := EvaluateMembershipDelta(from, to); !errors.Is(err, ErrDeltaInputsMismatched) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an unsettled side", func(t *testing.T) {
		unsettled := []TaskFact{task("t-1", nil), task("t-2", nil)}
		unsettled[1].Complete = false
		_, err := EvaluateMembershipDelta(
			deltaInput(t, f, view, "gen-1", evaluatedAt, unsettled),
			deltaInput(t, f, view, "gen-2", evaluatedAt, tasks),
		)
		if !errors.Is(err, ErrIncompleteEvidence) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an open coverage gap on either side", func(t *testing.T) {
		gapped := deltaInput(t, f, view, "gen-2", evaluatedAt, tasks)
		gapped.Facts.OpenGaps = []string{"gap-1"}
		_, err := EvaluateMembershipDelta(deltaInput(t, f, view, "gen-1", evaluatedAt, tasks), gapped)
		if !errors.Is(err, ErrIncompleteEvidence) {
			t.Fatalf("err = %v", err)
		}
	})
}
