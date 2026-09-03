package tasktemplate

import (
	"reflect"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func utcInstant(t *testing.T, value string) int64 {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Unix()
}

func (f fixture) recurringTemplate(t *testing.T, mutate func(*protocol.RecurrenceScheduleV1)) protocol.TemplateV1 {
	t.Helper()
	schedule := protocol.RecurrenceScheduleV1{
		Enabled: true, Frequency: protocol.RecurrenceDaily, Interval: 1,
		StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC",
		Count: int32Ptr(5), Missed: protocol.RecurrenceMissedCatchUp,
	}
	if mutate != nil {
		mutate(&schedule)
	}
	return f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.Issue.TitlePattern = "Daily report ${occurrence.date}"
		p.Issue.Recurrence = &schedule
	})
}

func (f fixture) recurrenceCandidate(t *testing.T, template protocol.TemplateV1, createdAt int64) RecurrenceTemplate {
	t.Helper()
	return RecurrenceTemplate{
		Coordinate: f.coordinate(t, template.TemplateID),
		EventID:    fixtureTemplateEvent,
		CreatedAt:  createdAt,
		Template:   template,
	}
}

func TestEvaluateRecurrenceCatchUpIsOrderedAndIdentified(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, nil)
	plan, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository,
		Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, 1)},
		At:         utcInstant(t, "2026-01-03T12:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Occurrences) != 3 {
		t.Fatalf("catch-up must return every missed occurrence, got %d", len(plan.Occurrences))
	}
	for index, occurrence := range plan.Occurrences {
		if index > 0 && plan.Occurrences[index-1].OccurrenceUTC >= occurrence.OccurrenceUTC {
			t.Fatal("occurrences must be ordered oldest first")
		}
		if int(occurrence.Index) != index {
			t.Fatalf("occurrence %d carries series index %d", index, occurrence.Index)
		}
		key, keyErr := protocol.RecurrenceOccurrenceKeyV1(occurrence.TemplateCoordinate, occurrence.TemplateEventID, occurrence.OccurrenceUTC, occurrence.Index)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		if occurrence.OccurrenceKey != key {
			t.Fatal("an occurrence key must be recomputable from the occurrence itself")
		}
		taskID, taskErr := protocol.RecurrenceTaskIDV1(key)
		if taskErr != nil {
			t.Fatal(taskErr)
		}
		if occurrence.TaskID != taskID {
			t.Fatal("a task id must be derived from its occurrence key")
		}
	}
	if plan.Occurrences[0].Title != "Daily report 2026-01-01" {
		t.Fatalf("title = %q; the pattern must expand from the occurrence", plan.Occurrences[0].Title)
	}
	if plan.Occurrences[0].OccurrenceLocal != "2026-01-01T09:00" {
		t.Fatalf("local instant = %q", plan.Occurrences[0].OccurrenceLocal)
	}
	if plan.Occurrences[0].NextOccurrence == nil ||
		*plan.Occurrences[0].NextOccurrence != plan.Occurrences[1].OccurrenceUTC {
		t.Fatal("an occurrence must name the next scheduled instant")
	}
	if plan.Evidence.EvaluatorRevision != protocol.RecurrenceEvaluatorRevisionV1 ||
		plan.Evidence.OccurrenceCount != 3 || plan.Evidence.InputDigest == "" {
		t.Fatalf("evidence = %+v", plan.Evidence)
	}
}

func TestEvaluateRecurrenceLatestOnlyCollapsesMissedRuns(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) {
		s.Missed = protocol.RecurrenceMissedLatestOnly
	})
	plan, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository,
		Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, 1)},
		At:         utcInstant(t, "2026-01-04T12:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Occurrences) != 1 {
		t.Fatalf("latest-only must return exactly one occurrence, got %d", len(plan.Occurrences))
	}
	if plan.Occurrences[0].OccurrenceUTC != utcInstant(t, "2026-01-04T09:00:00Z") {
		t.Fatalf("latest-only returned %d", plan.Occurrences[0].OccurrenceUTC)
	}
}

func TestEvaluateRecurrenceRespectsAuthoritativeInstances(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, nil)
	candidate := f.recurrenceCandidate(t, template, 1)
	at := utcInstant(t, "2026-01-03T12:00:00Z")

	first, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{candidate}, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	prior := make([]PriorInstance, 0, len(first.Occurrences))
	for _, occurrence := range first.Occurrences {
		prior = append(prior, PriorInstance{
			TemplateCoordinate: occurrence.TemplateCoordinate,
			OccurrenceUTC:      occurrence.OccurrenceUTC,
			OccurrenceKey:      occurrence.OccurrenceKey,
			TaskID:             occurrence.TaskID,
		})
	}

	// A second runner at the same instant, holding the first runner's results,
	// has nothing left to do. At-least-once converges rather than duplicating.
	second, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{candidate}, Prior: prior, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Occurrences) != 0 {
		t.Fatalf("a replayed run must plan nothing, got %d occurrences", len(second.Occurrences))
	}

	// Editing the template republishes the same schedule under a new event ID,
	// which changes every occurrence key. Suppression keys on the instant, so
	// one harmless edit does not re-create work that already exists.
	edited := candidate
	edited.EventID = "7777777777777777777777777777777777777777777777777777777777777777"
	third, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{edited}, Prior: prior, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Occurrences) != 0 {
		t.Fatalf("a template revision must not re-create existing occurrences, got %d", len(third.Occurrences))
	}
}

// A cursor is disposable; the authoritative instances are not. Losing every
// cursor must not change the plan.
func TestEvaluateRecurrenceIsDeterministicUnderPermutation(t *testing.T) {
	f := newFixture(t)
	daily := f.recurringTemplate(t, nil)
	weekly := f.issueTemplate(t, func(p *protocol.TemplateV1) {
		p.TemplateID = "weekly-sync"
		p.Issue.TitlePattern = "Sync ${occurrence.date}"
		p.Issue.Recurrence = &protocol.RecurrenceScheduleV1{
			Enabled: true, Frequency: protocol.RecurrenceWeekly, Interval: 1,
			StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC",
			Weekdays: []int32{1, 4}, Count: int32Ptr(4), Missed: protocol.RecurrenceMissedCatchUp,
		}
	})
	first := f.recurrenceCandidate(t, daily, 1)
	other := f.recurrenceCandidate(t, weekly, 1)
	other.EventID = "8888888888888888888888888888888888888888888888888888888888888888"
	at := utcInstant(t, "2026-01-08T12:00:00Z")

	forward, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{first, other}, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	backward, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{other, first}, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(forward, backward) {
		t.Fatal("the plan depends on the order facts were supplied in")
	}
	if forward.Evidence.InputDigest != backward.Evidence.InputDigest {
		t.Fatal("the input digest depends on supply order")
	}
	if len(forward.Occurrences) == 0 {
		t.Fatal("the permutation fixture proves nothing without occurrences")
	}
}

func TestEvaluateRecurrenceSkipsAndBounds(t *testing.T) {
	f := newFixture(t)

	t.Run("a disabled schedule plans nothing", func(t *testing.T) {
		template := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) { s.Enabled = false })
		plan, err := EvaluateRecurrence(RecurrenceRequest{
			Repository: f.repository,
			Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, 1)},
			At:         utcInstant(t, "2026-06-01T00:00:00Z"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Occurrences) != 0 || len(plan.Skipped) != 1 || plan.Skipped[0].Reason != ReasonSkipDisabled {
			t.Fatalf("plan = %+v", plan)
		}
	})

	t.Run("a non-recurring template is skipped rather than refused", func(t *testing.T) {
		plan, err := EvaluateRecurrence(RecurrenceRequest{
			Repository: f.repository,
			Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, f.issueTemplate(t, nil), 1)},
			At:         utcInstant(t, "2026-06-01T00:00:00Z"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Skipped) != 1 || plan.Skipped[0].Reason != ReasonSkipNotRecurring {
			t.Fatalf("plan = %+v", plan)
		}
	})

	t.Run("calendar slots before the revision existed are not occurrences", func(t *testing.T) {
		template := f.recurringTemplate(t, nil)
		published := utcInstant(t, "2026-01-03T00:00:00Z")
		plan, err := EvaluateRecurrence(RecurrenceRequest{
			Repository: f.repository,
			Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, published)},
			At:         utcInstant(t, "2026-01-04T12:00:00Z"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Occurrences) != 2 {
			t.Fatalf("publishing a back-dated schedule must not invent history: %d occurrences", len(plan.Occurrences))
		}
		if plan.Occurrences[0].OccurrenceUTC != utcInstant(t, "2026-01-03T09:00:00Z") {
			t.Fatalf("first occurrence = %d", plan.Occurrences[0].OccurrenceUTC)
		}
		// The index is a property of the schedule, not of when it was
		// published: the first instantiated occurrence is still series member 2.
		if plan.Occurrences[0].Index != 2 {
			t.Fatalf("series index = %d, want 2", plan.Occurrences[0].Index)
		}
	})

	t.Run("an exhausted series is reported", func(t *testing.T) {
		template := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) { s.Count = int32Ptr(1) })
		candidate := f.recurrenceCandidate(t, template, 1)
		at := utcInstant(t, "2026-06-01T00:00:00Z")
		plan, err := EvaluateRecurrence(RecurrenceRequest{
			Repository: f.repository, Templates: []RecurrenceTemplate{candidate},
			Prior: []PriorInstance{{TemplateCoordinate: candidate.Coordinate, OccurrenceUTC: utcInstant(t, "2026-01-01T09:00:00Z")}},
			At:    at,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Skipped) != 1 || plan.Skipped[0].Reason != ReasonSkipSeriesExhausted {
			t.Fatalf("plan = %+v", plan)
		}
	})

	t.Run("a plan is bounded and says so", func(t *testing.T) {
		template := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) { s.Count = int32Ptr(100) })
		plan, err := EvaluateRecurrence(RecurrenceRequest{
			Repository: f.repository,
			Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, 1)},
			At:         utcInstant(t, "2026-12-31T00:00:00Z"),
			Limit:      10,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Occurrences) != 10 || !plan.Evidence.Truncated {
			t.Fatalf("plan carried %d occurrences (truncated=%v)", len(plan.Occurrences), plan.Evidence.Truncated)
		}
	})
}

// The daylight-saving rules are frozen in the protocol; this proves the planner
// carries them through to occurrence identity rather than re-deriving instants.
func TestEvaluateRecurrenceCrossesADaylightSavingBoundary(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, func(s *protocol.RecurrenceScheduleV1) {
		s.TimeZone = "America/New_York"
		s.LocalTime = "02:30"
		s.StartDate = "2026-03-07"
		s.Count = int32Ptr(3)
	})
	plan, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository,
		Templates:  []RecurrenceTemplate{f.recurrenceCandidate(t, template, 1)},
		At:         utcInstant(t, "2026-03-10T12:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Occurrences) != 3 {
		t.Fatalf("occurrences = %d", len(plan.Occurrences))
	}
	// 2026-03-08 02:30 does not exist locally; the occurrence happens, shifted
	// forward past the gap, and is still series member 1.
	if plan.Occurrences[1].OccurrenceUTC != utcInstant(t, "2026-03-08T07:30:00Z") {
		t.Fatalf("spring-forward occurrence = %d", plan.Occurrences[1].OccurrenceUTC)
	}
	if plan.Occurrences[1].OccurrenceLocal != "2026-03-08T02:30" {
		t.Fatalf("local label = %q", plan.Occurrences[1].OccurrenceLocal)
	}
}

func TestEvaluateRecurrenceRefusesMalformedRequests(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, nil)
	candidate := f.recurrenceCandidate(t, template, 1)

	if _, err := EvaluateRecurrence(RecurrenceRequest{Repository: "", At: 1}); err == nil {
		t.Fatal("a request with no repository must be refused")
	}
	if _, err := EvaluateRecurrence(RecurrenceRequest{Repository: f.repository, At: 0}); err == nil {
		t.Fatal("a request with no explicit instant must be refused; the evaluator never reads a clock")
	}
	_, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{candidate, candidate}, At: 1,
	})
	requireRefusal(t, err, ReasonTemplateInvalid)

	_, err = EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{candidate}, At: 1,
		Prior: []PriorInstance{
			{TemplateCoordinate: candidate.Coordinate, OccurrenceUTC: 5},
			{TemplateCoordinate: candidate.Coordinate, OccurrenceUTC: 5},
		},
	})
	requireRefusal(t, err, ReasonFactsInvalid)
}

// An instantiation driven by an occurrence must be bound to that occurrence:
// the key is recomputed, not trusted.
func TestInstantiateIssueBindsToItsOccurrence(t *testing.T) {
	f := newFixture(t)
	template := f.recurringTemplate(t, nil)
	candidate := f.recurrenceCandidate(t, template, 1)
	plan, err := EvaluateRecurrence(RecurrenceRequest{
		Repository: f.repository, Templates: []RecurrenceTemplate{candidate},
		At: utcInstant(t, "2026-01-01T12:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	occurrence := plan.Occurrences[0]
	context := &OccurrenceContext{
		UTC: occurrence.OccurrenceUTC, Local: occurrence.OccurrenceLocal,
		Index: occurrence.Index, Key: occurrence.OccurrenceKey,
	}
	result, err := InstantiateIssue(IssueInstantiationInput{
		Revision: f.revision(t, template, 1), Facts: f.facts(t, nil), Occurrence: context,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TaskID != occurrence.TaskID || result.Title != occurrence.Title {
		t.Fatalf("instantiation disagrees with the plan: %q/%q", result.TaskID, result.Title)
	}
	if result.RecurrenceRule != occurrence.RecurrenceRule {
		t.Fatal("the created task must record the same canonical rule the plan used")
	}
	if result.NextOccurrence == nil || *result.NextOccurrence != *occurrence.NextOccurrence {
		t.Fatal("the created task must record the same next scheduled instant")
	}
	if _, err := protocol.ParseRecurrenceRuleV1(result.RecurrenceRule); err != nil {
		t.Fatalf("a recorded rule must parse back: %v", err)
	}

	forged := *context
	forged.Index = 4
	_, err = InstantiateIssue(IssueInstantiationInput{
		Revision: f.revision(t, template, 1), Facts: f.facts(t, nil), Occurrence: &forged,
	})
	requireRefusal(t, err, ReasonOccurrenceInvalid)
}
