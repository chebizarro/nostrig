package tasktemplate

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// MaxRecurrencePlanOccurrences bounds one plan.
//
// A catch-up schedule that nobody ran for a year would otherwise turn one
// command into thousands of signed creates. The cap is on the plan rather than
// on the schedule so the remainder stays due: the next run picks up where this
// one stopped, and the plan says it was truncated.
const MaxRecurrencePlanOccurrences = 256

// RecurrenceTemplate is one exact template revision a run considers.
type RecurrenceTemplate struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
	// CreatedAt is the outer event timestamp. Calendar slots that fall before a
	// revision existed are not occurrences: publishing a schedule that started
	// last year must not retroactively invent a year of work.
	CreatedAt int64               `json:"created_at"`
	Template  protocol.TemplateV1 `json:"template"`
}

// PriorInstance is one authoritative task that already exists for an
// occurrence.
//
// These come from signed task state, never from a worker cursor. A cursor is a
// disposable optimization; if it is lost, wrong, or ahead of reality, the
// authoritative instances still say exactly which occurrences exist.
type PriorInstance struct {
	TemplateCoordinate string `json:"template_coordinate"`
	OccurrenceUTC      int64  `json:"occurrence_utc"`
	OccurrenceKey      string `json:"occurrence_key,omitempty"`
	TaskID             string `json:"task_id,omitempty"`
}

// RecurrenceRequest is one complete, self-contained recurrence question.
type RecurrenceRequest struct {
	Repository string               `json:"repository"`
	Templates  []RecurrenceTemplate `json:"templates"`
	Prior      []PriorInstance      `json:"prior,omitempty"`
	// At is the explicit UTC evaluation instant in whole seconds. It is
	// supplied rather than read from a clock so that a rerun, a replay, a
	// second runner, and a relay-direct client all compute the same plan.
	At int64 `json:"at"`
	// Limit bounds the plan. Zero means MaxRecurrencePlanOccurrences.
	Limit int `json:"limit,omitempty"`
}

// SkippedTemplate records a template the run considered and did not schedule.
type SkippedTemplate struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
	Reason     string `json:"reason"`
}

// Occurrence is one due instance, fully identified.
type Occurrence struct {
	TemplateCoordinate string `json:"template_coordinate"`
	TemplateEventID    string `json:"template_event_id"`
	OccurrenceUTC      int64  `json:"occurrence_utc"`
	// OccurrenceLocal is the resolved wall-clock instant in the schedule's
	// zone. It is carried alongside the UTC instant deliberately: two readers
	// whose zone databases disagree produce different UTC instants and
	// therefore different keys, which surfaces as a visible divergence instead
	// of two clients quietly disagreeing about the same task.
	OccurrenceLocal string `json:"occurrence_local"`
	Index           int32  `json:"index"`
	OccurrenceKey   string `json:"occurrence_key"`
	TaskID          string `json:"task_id"`
	Title           string `json:"title"`
	RecurrenceRule  string `json:"recurrence_rule"`
	NextOccurrence  *int64 `json:"next_occurrence,omitempty"`
}

// RecurrenceEvidence is the reproducible proof of what was evaluated and how.
type RecurrenceEvidence struct {
	Schema            string `json:"schema"`
	Repository        string `json:"repository"`
	EvaluatorRevision string `json:"evaluator_revision"`
	EvaluatedAt       int64  `json:"evaluated_at"`
	TemplateCount     int    `json:"template_count"`
	OccurrenceCount   int    `json:"occurrence_count"`
	Truncated         bool   `json:"truncated,omitempty"`
	InputDigest       string `json:"input_digest"`
	ResultDigest      string `json:"result_digest"`
}

// RecurrencePlan is the complete ordered answer plus its evidence.
type RecurrencePlan struct {
	Occurrences []Occurrence       `json:"occurrences,omitempty"`
	Skipped     []SkippedTemplate  `json:"skipped,omitempty"`
	Evidence    RecurrenceEvidence `json:"evidence"`
}

type seriesPoint struct {
	index int32
	local string
	utc   int64
}

// EvaluateRecurrence computes every occurrence that is due at an explicit UTC
// instant, in one deterministic order.
//
// It is at-least-once by construction and says so. Identity is derived -- the
// occurrence key is a digest of the template revision, the instant, and the
// index, and the task ID is derived from the key -- so two runners that
// evaluate the same facts create the same task rather than two. That is
// convergence, not exactly-once: nothing here prevents two coordinators from
// each publishing an operation history for the same task ID, and the
// materializer, not this function, is what makes them one task.
func EvaluateRecurrence(request RecurrenceRequest) (RecurrencePlan, error) {
	if request.Repository == "" {
		return RecurrencePlan{}, refuse(ReasonFactsInvalid, "a recurrence request must name its repository")
	}
	if err := protocol.ValidateRepositoryCoordinate(request.Repository); err != nil {
		return RecurrencePlan{}, refuse(ReasonFactsInvalid, "repository: %v", err)
	}
	limit := request.Limit
	if limit <= 0 || limit > MaxRecurrencePlanOccurrences {
		limit = MaxRecurrencePlanOccurrences
	}

	canonical, err := CanonicalRecurrenceRequest(request)
	if err != nil {
		return RecurrencePlan{}, err
	}

	// Prior instances are keyed on (template coordinate, occurrence instant)
	// rather than on the occurrence key. A template edit republishes the same
	// schedule under a new event ID, which changes every key; keying on the key
	// alone would make one harmless edit re-create every occurrence the old
	// revision already produced.
	existing := make(map[string]struct{}, len(canonical.Prior))
	for _, prior := range canonical.Prior {
		existing[priorKey(prior.TemplateCoordinate, prior.OccurrenceUTC)] = struct{}{}
	}

	occurrences := make([]Occurrence, 0, 16)
	skipped := make([]SkippedTemplate, 0, 4)
	truncated := false

	for _, candidate := range canonical.Templates {
		template := candidate.Template
		if template.Variant != protocol.TemplateVariantIssue || template.Issue == nil || template.Issue.Recurrence == nil {
			skipped = append(skipped, SkippedTemplate{Coordinate: candidate.Coordinate, EventID: candidate.EventID, Reason: ReasonSkipNotRecurring})
			continue
		}
		if template.Repository != canonical.Repository {
			return RecurrencePlan{}, refuse(ReasonTemplateScope, "template %q is not anchored in repository %s", candidate.Coordinate, canonical.Repository)
		}
		schedule := *template.Issue.Recurrence
		if !schedule.Enabled {
			skipped = append(skipped, SkippedTemplate{Coordinate: candidate.Coordinate, EventID: candidate.EventID, Reason: ReasonSkipDisabled})
			continue
		}
		rule, ruleErr := protocol.CanonicalRecurrenceRuleV1(schedule)
		if ruleErr != nil {
			return RecurrencePlan{}, refuse(ReasonTemplateInvalid, "template %q recurrence: %v", candidate.Coordinate, ruleErr)
		}
		series, seriesErr := resolveSeries(schedule)
		if seriesErr != nil {
			return RecurrencePlan{}, seriesErr
		}

		due := make([]seriesPoint, 0, 8)
		for _, point := range series {
			if point.utc > canonical.At {
				break
			}
			if point.utc < candidate.CreatedAt {
				continue
			}
			if _, present := existing[priorKey(candidate.Coordinate, point.utc)]; present {
				continue
			}
			due = append(due, point)
		}
		if len(due) == 0 {
			if len(series) == 0 || series[len(series)-1].utc <= canonical.At {
				skipped = append(skipped, SkippedTemplate{Coordinate: candidate.Coordinate, EventID: candidate.EventID, Reason: ReasonSkipSeriesExhausted})
			}
			continue
		}
		if schedule.Missed == protocol.RecurrenceMissedLatestOnly {
			due = due[len(due)-1:]
		}
		if len(due) > limit {
			due = due[:limit]
			truncated = true
		}

		for _, point := range due {
			key, keyErr := protocol.RecurrenceOccurrenceKeyV1(candidate.Coordinate, candidate.EventID, point.utc, point.index)
			if keyErr != nil {
				return RecurrencePlan{}, refuse(ReasonOccurrenceInvalid, "%v", keyErr)
			}
			taskID, taskErr := protocol.RecurrenceTaskIDV1(key)
			if taskErr != nil {
				return RecurrencePlan{}, refuse(ReasonOccurrenceInvalid, "%v", taskErr)
			}
			context := &OccurrenceContext{UTC: point.utc, Local: point.local, Index: point.index, Key: key}
			title, titleErr := resolveTitle(template.Issue.TitlePattern, nil, context)
			if titleErr != nil {
				return RecurrencePlan{}, titleErr
			}
			occurrences = append(occurrences, Occurrence{
				TemplateCoordinate: candidate.Coordinate,
				TemplateEventID:    candidate.EventID,
				OccurrenceUTC:      point.utc,
				OccurrenceLocal:    point.local,
				Index:              point.index,
				OccurrenceKey:      key,
				TaskID:             taskID,
				Title:              title,
				RecurrenceRule:     rule,
				NextOccurrence:     nextInSeries(series, point.utc),
			})
		}
	}

	// One total order, chosen so that a catch-up run replays history forwards
	// and two runners that produced the same set produce the same list.
	sort.SliceStable(occurrences, func(i, j int) bool {
		if occurrences[i].OccurrenceUTC != occurrences[j].OccurrenceUTC {
			return occurrences[i].OccurrenceUTC < occurrences[j].OccurrenceUTC
		}
		return occurrences[i].OccurrenceKey < occurrences[j].OccurrenceKey
	})
	if len(occurrences) > limit {
		occurrences = occurrences[:limit]
		truncated = true
	}
	sort.SliceStable(skipped, func(i, j int) bool { return skipped[i].Coordinate < skipped[j].Coordinate })
	if len(occurrences) == 0 {
		occurrences = nil
	}
	if len(skipped) == 0 {
		skipped = nil
	}

	plan := RecurrencePlan{Occurrences: occurrences, Skipped: skipped}
	inputDigest, err := digestJSON(canonical)
	if err != nil {
		return RecurrencePlan{}, err
	}
	resultDigest, err := digestJSON(struct {
		Occurrences []Occurrence      `json:"occurrences"`
		Skipped     []SkippedTemplate `json:"skipped"`
	}{plan.Occurrences, plan.Skipped})
	if err != nil {
		return RecurrencePlan{}, err
	}
	plan.Evidence = RecurrenceEvidence{
		Schema:            SchemaTemplateEvaluationV1,
		Repository:        canonical.Repository,
		EvaluatorRevision: protocol.RecurrenceEvaluatorRevisionV1,
		EvaluatedAt:       canonical.At,
		TemplateCount:     len(canonical.Templates),
		OccurrenceCount:   len(plan.Occurrences),
		Truncated:         truncated,
		InputDigest:       inputDigest,
		ResultDigest:      resultDigest,
	}
	return plan, nil
}

// resolveSeries maps a schedule's complete local date series onto exact UTC
// instants once, so a plan does not recompute the calendar per occurrence.
func resolveSeries(schedule protocol.RecurrenceScheduleV1) ([]seriesPoint, error) {
	dates, err := protocol.RecurrenceLocalDatesV1(schedule)
	if err != nil {
		return nil, refuse(ReasonTemplateInvalid, "recurrence series: %v", err)
	}
	points := make([]seriesPoint, 0, len(dates))
	for index, date := range dates {
		instant, instantErr := protocol.ResolveRecurrenceInstantV1(schedule, date)
		if instantErr != nil {
			return nil, refuse(ReasonTemplateInvalid, "recurrence instant: %v", instantErr)
		}
		points = append(points, seriesPoint{index: int32(index), local: date + "T" + schedule.LocalTime, utc: instant})
	}
	return points, nil
}

func nextInSeries(series []seriesPoint, after int64) *int64 {
	for _, point := range series {
		if point.utc > after {
			value := point.utc
			return &value
		}
	}
	return nil
}

// nextOccurrenceAfter is the single-schedule form used when one instantiation
// records its own next scheduled instant.
func nextOccurrenceAfter(schedule protocol.RecurrenceScheduleV1, after int64) (*int64, error) {
	series, err := resolveSeries(schedule)
	if err != nil {
		return nil, err
	}
	return nextInSeries(series, after), nil
}

func priorKey(coordinate string, occurrenceUTC int64) string {
	return coordinate + "\x00" + formatInt(occurrenceUTC)
}
