package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Recurrence is a bounded calendar vocabulary, not a scheduler.
//
// The subset is deliberately small -- three frequencies, an interval, a start
// date, a local time of day, an IANA zone, an optional weekday set, exactly one
// termination bound, and one missed-run policy -- because every reader has to
// compute the same instants from the same signed bytes. RRULE's full grammar
// (BYSETPOS, BYYEARDAY, WKST interactions, floating times, RDATE/EXDATE) has
// well-known implementation divergences; a rule that two honest clients answer
// differently is not a rule, it is a race. Anything outside this subset is
// refused rather than approximated.
const (
	// RecurrenceEvaluatorRevisionV1 names the frozen evaluation semantics. It
	// participates in the occurrence key, so a future revision that computed
	// different instants would compute different identities rather than
	// silently colliding with this one's.
	RecurrenceEvaluatorRevisionV1 = "manifest.recurrence.v1"
	// RecurrenceOccurrenceFramingV1 is the domain separator of the occurrence
	// key digest.
	RecurrenceOccurrenceFramingV1 = "manifest.recurrence-occurrence.v1"
	// RecurrenceTaskIDPrefixV1 prefixes the deterministic task ID of a
	// recurring instance.
	RecurrenceTaskIDPrefixV1 = "recurrence-"
)

// Frozen recurrence bounds.
const (
	MaxRecurrenceDailyInterval   = 365
	MaxRecurrenceWeeklyInterval  = 52
	MaxRecurrenceMonthlyInterval = 24
	// MaxRecurrenceCount bounds an explicit occurrence count.
	MaxRecurrenceCount = 10000
	// MaxRecurrenceHorizonYears bounds how far after its start date a schedule
	// may end. A schedule is signed state that a worker will keep acting on, so
	// "forever" is not offered: renewing is one signed revision.
	MaxRecurrenceHorizonYears = 10
	// MaxRecurrenceSeriesLength hard-bounds the enumerated series so a
	// malformed-but-valid combination can never make an evaluator allocate
	// without limit.
	MaxRecurrenceSeriesLength = MaxRecurrenceCount
	// MaxRecurrenceRuleBytes bounds the canonical rule string a task records.
	MaxRecurrenceRuleBytes = 512
)

// RecurrenceFrequencyV1 is the closed frequency vocabulary.
type RecurrenceFrequencyV1 string

const (
	RecurrenceDaily   RecurrenceFrequencyV1 = "daily"
	RecurrenceWeekly  RecurrenceFrequencyV1 = "weekly"
	RecurrenceMonthly RecurrenceFrequencyV1 = "monthly"
)

var recurrenceFrequencies = map[RecurrenceFrequencyV1]int32{
	RecurrenceDaily: MaxRecurrenceDailyInterval, RecurrenceWeekly: MaxRecurrenceWeeklyInterval,
	RecurrenceMonthly: MaxRecurrenceMonthlyInterval,
}

func (f RecurrenceFrequencyV1) Valid() bool {
	_, ok := recurrenceFrequencies[f]
	return ok
}

// RecurrenceFrequencies returns the complete sorted frequency vocabulary.
func RecurrenceFrequencies() []RecurrenceFrequencyV1 {
	out := make([]RecurrenceFrequencyV1, 0, len(recurrenceFrequencies))
	for frequency := range recurrenceFrequencies {
		out = append(out, frequency)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// RecurrenceMissedV1 is the closed policy for occurrences that came due while
// nothing was running.
//
// It is signed state rather than a worker flag because it changes what work
// exists: a nightly report that nobody ran for a week is either seven pieces of
// work or one, and only the team that defined the schedule can say which.
type RecurrenceMissedV1 string

const (
	// RecurrenceMissedCatchUp instantiates every missed occurrence, oldest
	// first.
	RecurrenceMissedCatchUp RecurrenceMissedV1 = "catch-up"
	// RecurrenceMissedLatestOnly instantiates only the most recent missed
	// occurrence.
	RecurrenceMissedLatestOnly RecurrenceMissedV1 = "latest-only"
)

func (m RecurrenceMissedV1) Valid() bool {
	return m == RecurrenceMissedCatchUp || m == RecurrenceMissedLatestOnly
}

// RecurrenceMissedPolicies returns the complete sorted policy vocabulary.
func RecurrenceMissedPolicies() []RecurrenceMissedV1 {
	return []RecurrenceMissedV1{RecurrenceMissedCatchUp, RecurrenceMissedLatestOnly}
}

// RecurrenceScheduleV1 is the frozen recurrence definition an issue template
// carries.
type RecurrenceScheduleV1 struct {
	// Enabled is required rather than implied by presence, so pausing a
	// schedule is a one-field revision that keeps the definition readable
	// instead of deleting it and losing what it used to say.
	Enabled   bool                  `json:"enabled"`
	Frequency RecurrenceFrequencyV1 `json:"frequency"`
	Interval  int32                 `json:"interval"`
	StartDate string                `json:"start_date"`
	LocalTime string                `json:"local_time"`
	TimeZone  string                `json:"time_zone"`
	// Weekdays are ISO weekdays 1..7 (Monday..Sunday) and are required by, and
	// permitted only for, weekly schedules.
	Weekdays []int32 `json:"weekdays,omitempty"`
	// Exactly one of EndDate and Count terminates the series.
	EndDate string             `json:"end_date,omitempty"`
	Count   *int32             `json:"count,omitempty"`
	Missed  RecurrenceMissedV1 `json:"missed"`
}

// CanonicalRecurrenceScheduleV1 validates a schedule and returns its canonical
// form.
func CanonicalRecurrenceScheduleV1(input RecurrenceScheduleV1) (RecurrenceScheduleV1, error) {
	schedule := input
	limit, known := recurrenceFrequencies[schedule.Frequency]
	if !known {
		return RecurrenceScheduleV1{}, fmt.Errorf("unknown frequency %q", schedule.Frequency)
	}
	if schedule.Interval < 1 || schedule.Interval > limit {
		return RecurrenceScheduleV1{}, fmt.Errorf("%s interval must be 1..%d", schedule.Frequency, limit)
	}
	start, err := parseTemplateDate(schedule.StartDate)
	if err != nil {
		return RecurrenceScheduleV1{}, fmt.Errorf("start_date: %w", err)
	}
	if _, err := parseRecurrenceLocalTime(schedule.LocalTime); err != nil {
		return RecurrenceScheduleV1{}, err
	}
	if _, err := recurrenceLocation(schedule.TimeZone); err != nil {
		return RecurrenceScheduleV1{}, err
	}

	switch schedule.Frequency {
	case RecurrenceWeekly:
		if len(schedule.Weekdays) == 0 {
			return RecurrenceScheduleV1{}, fmt.Errorf("a weekly schedule must name 1..7 ISO weekdays")
		}
		if len(schedule.Weekdays) > 7 {
			return RecurrenceScheduleV1{}, fmt.Errorf("a weekly schedule must name at most 7 weekdays")
		}
		weekdays := append([]int32(nil), schedule.Weekdays...)
		sort.Slice(weekdays, func(i, j int) bool { return weekdays[i] < weekdays[j] })
		for index, weekday := range weekdays {
			if weekday < 1 || weekday > 7 {
				return RecurrenceScheduleV1{}, fmt.Errorf("weekday %d is not an ISO weekday 1..7", weekday)
			}
			if index > 0 && weekdays[index-1] == weekday {
				return RecurrenceScheduleV1{}, fmt.Errorf("weekday %d is repeated", weekday)
			}
		}
		schedule.Weekdays = weekdays
	default:
		if len(schedule.Weekdays) != 0 {
			return RecurrenceScheduleV1{}, fmt.Errorf("only a weekly schedule names weekdays")
		}
		schedule.Weekdays = nil
	}

	switch {
	case schedule.EndDate != "" && schedule.Count != nil:
		return RecurrenceScheduleV1{}, fmt.Errorf("a schedule terminates with exactly one of end_date and count")
	case schedule.EndDate != "":
		end, endErr := parseTemplateDate(schedule.EndDate)
		if endErr != nil {
			return RecurrenceScheduleV1{}, fmt.Errorf("end_date: %w", endErr)
		}
		if end.Before(start) {
			return RecurrenceScheduleV1{}, fmt.Errorf("end_date is earlier than start_date")
		}
		if end.After(start.AddDate(MaxRecurrenceHorizonYears, 0, 0)) {
			return RecurrenceScheduleV1{}, fmt.Errorf("end_date must be within %d years of start_date", MaxRecurrenceHorizonYears)
		}
	case schedule.Count != nil:
		if *schedule.Count < 1 || *schedule.Count > MaxRecurrenceCount {
			return RecurrenceScheduleV1{}, fmt.Errorf("count must be 1..%d", MaxRecurrenceCount)
		}
	default:
		// An unbounded schedule would commit a repository to work nobody has
		// looked at since the day it was signed.
		return RecurrenceScheduleV1{}, fmt.Errorf("a schedule must terminate with an end_date or a count")
	}

	if !schedule.Missed.Valid() {
		return RecurrenceScheduleV1{}, fmt.Errorf("unknown missed policy %q", schedule.Missed)
	}
	return schedule, nil
}

// ValidateRecurrenceSchedule reports whether a schedule is valid and already
// canonical.
func ValidateRecurrenceSchedule(schedule RecurrenceScheduleV1) error {
	canonical, err := CanonicalRecurrenceScheduleV1(schedule)
	if err != nil {
		return err
	}
	if !recurrenceScheduleEqual(canonical, schedule) {
		return fmt.Errorf("recurrence schedule is not canonically ordered")
	}
	return nil
}

func recurrenceScheduleEqual(left, right RecurrenceScheduleV1) bool {
	if left.Enabled != right.Enabled || left.Frequency != right.Frequency ||
		left.Interval != right.Interval || left.StartDate != right.StartDate ||
		left.LocalTime != right.LocalTime || left.TimeZone != right.TimeZone ||
		left.EndDate != right.EndDate || left.Missed != right.Missed {
		return false
	}
	if (left.Count == nil) != (right.Count == nil) {
		return false
	}
	if left.Count != nil && *left.Count != *right.Count {
		return false
	}
	if len(left.Weekdays) != len(right.Weekdays) {
		return false
	}
	for index := range left.Weekdays {
		if left.Weekdays[index] != right.Weekdays[index] {
			return false
		}
	}
	return true
}

// CanonicalRecurrenceRuleV1 renders a schedule as the single canonical string a
// recurring task records in TaskStateV3.RecurrenceRule.
//
// The task field is one opaque string, so the rule is written in exactly one
// spelling with a fixed field order and a version marker. A reader of the task
// alone can parse it back and recompute the same series the template defines --
// which is what keeps the task's own signed state, rather than a worker's
// cursor, the thing that says when it recurs.
func CanonicalRecurrenceRuleV1(input RecurrenceScheduleV1) (string, error) {
	schedule, err := CanonicalRecurrenceScheduleV1(input)
	if err != nil {
		return "", err
	}
	parts := []string{
		RecurrenceEvaluatorRevisionV1,
		"enabled=" + strconv.FormatBool(schedule.Enabled),
		"freq=" + string(schedule.Frequency),
		"interval=" + strconv.FormatInt(int64(schedule.Interval), 10),
		"start=" + schedule.StartDate,
		"time=" + schedule.LocalTime,
		"tz=" + schedule.TimeZone,
	}
	if len(schedule.Weekdays) > 0 {
		days := make([]string, 0, len(schedule.Weekdays))
		for _, weekday := range schedule.Weekdays {
			days = append(days, strconv.FormatInt(int64(weekday), 10))
		}
		parts = append(parts, "weekdays="+strings.Join(days, ","))
	}
	if schedule.EndDate != "" {
		parts = append(parts, "end="+schedule.EndDate)
	} else {
		parts = append(parts, "count="+strconv.FormatInt(int64(*schedule.Count), 10))
	}
	parts = append(parts, "missed="+string(schedule.Missed))
	rule := strings.Join(parts, ";")
	if len(rule) > MaxRecurrenceRuleBytes {
		return "", fmt.Errorf("recurrence rule exceeds %d bytes", MaxRecurrenceRuleBytes)
	}
	return rule, nil
}

// ParseRecurrenceRuleV1 reads a canonical rule string back into a schedule. The
// round trip is required to be exact, so there is exactly one spelling of one
// schedule.
func ParseRecurrenceRuleV1(rule string) (RecurrenceScheduleV1, error) {
	if len(rule) > MaxRecurrenceRuleBytes {
		return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule exceeds %d bytes", MaxRecurrenceRuleBytes)
	}
	parts := strings.Split(rule, ";")
	if len(parts) == 0 || parts[0] != RecurrenceEvaluatorRevisionV1 {
		return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule must begin with %s", RecurrenceEvaluatorRevisionV1)
	}
	schedule := RecurrenceScheduleV1{}
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts[1:] {
		name, value, found := strings.Cut(part, "=")
		if !found || name == "" {
			return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule component %q is not name=value", part)
		}
		if _, duplicate := seen[name]; duplicate {
			return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule repeats %q", name)
		}
		seen[name] = struct{}{}
		switch name {
		case "enabled":
			switch value {
			case "true":
				schedule.Enabled = true
			case "false":
				schedule.Enabled = false
			default:
				return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule enabled must be true or false")
			}
		case "freq":
			schedule.Frequency = RecurrenceFrequencyV1(value)
		case "interval":
			number, ok := parseCanonicalInt64(value)
			if !ok || number < 1 || number > int64(^uint32(0)>>1) {
				return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule interval must be a canonical positive integer")
			}
			schedule.Interval = int32(number)
		case "start":
			schedule.StartDate = value
		case "time":
			schedule.LocalTime = value
		case "tz":
			schedule.TimeZone = value
		case "weekdays":
			for _, day := range strings.Split(value, ",") {
				number, ok := parseCanonicalInt64(day)
				if !ok {
					return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule weekday %q is not canonical", day)
				}
				schedule.Weekdays = append(schedule.Weekdays, int32(number))
			}
		case "end":
			schedule.EndDate = value
		case "count":
			number, ok := parseCanonicalInt64(value)
			if !ok || number < 1 || number > MaxRecurrenceCount {
				return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule count must be 1..%d", MaxRecurrenceCount)
			}
			count := int32(number)
			schedule.Count = &count
		case "missed":
			schedule.Missed = RecurrenceMissedV1(value)
		default:
			return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule names unknown component %q", name)
		}
	}
	canonical, err := CanonicalRecurrenceScheduleV1(schedule)
	if err != nil {
		return RecurrenceScheduleV1{}, err
	}
	rebuilt, err := CanonicalRecurrenceRuleV1(canonical)
	if err != nil {
		return RecurrenceScheduleV1{}, err
	}
	if rebuilt != rule {
		return RecurrenceScheduleV1{}, fmt.Errorf("recurrence rule is not canonically spelled")
	}
	return canonical, nil
}

// RecurrenceLocalDatesV1 enumerates the complete local calendar-date series a
// schedule defines, in ascending order.
//
// The series is a property of the schedule alone -- not of when it was
// published, when it is evaluated, or what has already run -- so an occurrence
// index means the same thing to every reader forever. Callers filter it; they
// never renumber it.
func RecurrenceLocalDatesV1(input RecurrenceScheduleV1) ([]string, error) {
	schedule, err := CanonicalRecurrenceScheduleV1(input)
	if err != nil {
		return nil, err
	}
	start, err := parseTemplateDate(schedule.StartDate)
	if err != nil {
		return nil, err
	}
	var end time.Time
	if schedule.EndDate != "" {
		if end, err = parseTemplateDate(schedule.EndDate); err != nil {
			return nil, err
		}
	}
	limit := MaxRecurrenceSeriesLength
	if schedule.Count != nil {
		limit = int(*schedule.Count)
	}

	dates := make([]string, 0, 16)
	emit := func(day time.Time) bool {
		if day.Before(start) {
			return true
		}
		if schedule.EndDate != "" && day.After(end) {
			return false
		}
		dates = append(dates, day.Format(templateDateLayout))
		return len(dates) < limit
	}

	switch schedule.Frequency {
	case RecurrenceDaily:
		for step := 0; ; step++ {
			day := start.AddDate(0, 0, step*int(schedule.Interval))
			if !emit(day) {
				break
			}
			if step > MaxRecurrenceSeriesLength {
				return nil, fmt.Errorf("recurrence series exceeds %d occurrences", MaxRecurrenceSeriesLength)
			}
		}
	case RecurrenceWeekly:
		// Weeks are ISO weeks beginning Monday, counted from the week that
		// contains start_date. The first week may begin before start_date; its
		// earlier weekdays are simply not in the series.
		weekStart := start.AddDate(0, 0, -(isoWeekday(start) - 1))
		running := true
		for step := 0; running; step++ {
			base := weekStart.AddDate(0, 0, step*7*int(schedule.Interval))
			if schedule.EndDate != "" && base.After(end) {
				break
			}
			for _, weekday := range schedule.Weekdays {
				day := base.AddDate(0, 0, int(weekday)-1)
				if !emit(day) {
					running = false
					break
				}
			}
			if step > MaxRecurrenceSeriesLength {
				return nil, fmt.Errorf("recurrence series exceeds %d occurrences", MaxRecurrenceSeriesLength)
			}
		}
	case RecurrenceMonthly:
		// The day-of-month comes from start_date. A month that has no such day
		// is skipped and does not consume the count: "the 31st" means the 31st,
		// and silently moving it to the 30th would make a monthly schedule
		// produce dates its author never wrote.
		day := start.Day()
		for step := 0; ; step++ {
			base := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC).
				AddDate(0, step*int(schedule.Interval), 0)
			if schedule.EndDate != "" && base.After(end) {
				break
			}
			if daysInMonth(base.Year(), base.Month()) < day {
				if step > MaxRecurrenceSeriesLength {
					return nil, fmt.Errorf("recurrence series exceeds %d occurrences", MaxRecurrenceSeriesLength)
				}
				continue
			}
			if !emit(time.Date(base.Year(), base.Month(), day, 0, 0, 0, 0, time.UTC)) {
				break
			}
			if step > MaxRecurrenceSeriesLength {
				return nil, fmt.Errorf("recurrence series exceeds %d occurrences", MaxRecurrenceSeriesLength)
			}
		}
	}
	return dates, nil
}

// ResolveRecurrenceInstantV1 maps one local calendar date of a schedule onto the
// exact UTC instant it occurs at.
//
// Two civil-time edge cases have to be decided rather than inherited, because
// Go's time.Date explicitly does not guarantee a choice for either:
//
//   - A local time that does not exist (spring forward) is shifted forward by
//     the zone's exact gap. The occurrence happens; it does not vanish.
//   - A local time that exists twice (fall back) resolves to the earlier UTC
//     instant. Work that was due at 01:30 is due the first time 01:30 happens.
func ResolveRecurrenceInstantV1(schedule RecurrenceScheduleV1, localDate string) (int64, error) {
	if _, err := parseRecurrenceLocalTime(schedule.LocalTime); err != nil {
		return 0, err
	}
	if _, err := parseTemplateDate(localDate); err != nil {
		return 0, err
	}
	location, err := recurrenceLocation(schedule.TimeZone)
	if err != nil {
		return 0, err
	}
	wall := localDate + "T" + schedule.LocalTime
	naive, err := time.ParseInLocation("2006-01-02T15:04", wall, time.UTC)
	if err != nil {
		return 0, fmt.Errorf("local instant %q is not a calendar time", wall)
	}

	// Probe the offsets in force around the naive instant. One day either side
	// covers every transition a civil calendar performs at once.
	naiveSeconds := naive.Unix()
	offsets := map[int]struct{}{}
	for _, probe := range []int64{naiveSeconds - 86400, naiveSeconds, naiveSeconds + 86400} {
		_, offset := time.Unix(probe, 0).In(location).Zone()
		offsets[offset] = struct{}{}
	}
	candidates := make([]int64, 0, len(offsets))
	for offset := range offsets {
		candidates = append(candidates, naiveSeconds-int64(offset))
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })

	valid := make([]int64, 0, len(candidates))
	for _, candidate := range candidates {
		if time.Unix(candidate, 0).In(location).Format("2006-01-02T15:04") == wall {
			valid = append(valid, candidate)
		}
	}
	if len(valid) > 0 {
		// Ambiguous local times resolve to the earlier instant.
		return valid[0], nil
	}
	// The local time does not exist: shift forward past the gap, which is the
	// latest candidate -- the one computed with the pre-transition offset.
	return candidates[len(candidates)-1], nil
}

// RecurrenceOccurrenceKeyV1 is the frozen identity of one occurrence: the
// evaluator revision, the exact template coordinate and revision, the
// occurrence instant, and its index in the series.
//
// The framing is length-prefixed for the same reason the notification
// idempotency key is: no two different component tuples may concatenate into
// one string. Recurrence instantiation is at-least-once, so two runners will
// sometimes derive this key twice; they must never derive two different
// occurrences under it once.
func RecurrenceOccurrenceKeyV1(templateCoordinate, templateEventID string, occurrenceUTC int64, index int32) (string, error) {
	if _, _, _, _, _, err := ParseTemplateCoordinate(templateCoordinate); err != nil {
		return "", fmt.Errorf("occurrence template coordinate: %w", err)
	}
	if !lowerHexID(templateEventID) {
		return "", fmt.Errorf("occurrence template_event_id must be a lowercase event ID")
	}
	if index < 0 {
		return "", fmt.Errorf("occurrence index must not be negative")
	}
	var builder strings.Builder
	builder.WriteString(RecurrenceOccurrenceFramingV1)
	builder.WriteByte('\n')
	for _, field := range []struct{ name, value string }{
		{"evaluator_revision", RecurrenceEvaluatorRevisionV1},
		{"template_coordinate", templateCoordinate},
		{"template_event_id", templateEventID},
		{"occurrence_utc", strconv.FormatInt(occurrenceUTC, 10)},
		{"occurrence_index", strconv.FormatInt(int64(index), 10)},
	} {
		fmt.Fprintf(&builder, "%s=%d:%s\n", field.name, len(field.value), field.value)
	}
	digest := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(digest[:]), nil
}

// RecurrenceTaskIDV1 is the deterministic task ID one occurrence key names. Two
// runners that computed the same occurrence create the same task, so a
// duplicate run converges instead of forking the queue.
func RecurrenceTaskIDV1(occurrenceKey string) (string, error) {
	if !lowerHexID(occurrenceKey) {
		return "", fmt.Errorf("occurrence key must be a lowercase SHA-256 digest")
	}
	return RecurrenceTaskIDPrefixV1 + occurrenceKey, nil
}

// ParseRecurrenceTaskIDV1 recovers the occurrence key a deterministic task ID
// names.
func ParseRecurrenceTaskIDV1(taskID string) (string, error) {
	if !strings.HasPrefix(taskID, RecurrenceTaskIDPrefixV1) {
		return "", fmt.Errorf("task ID is not a recurrence instance")
	}
	key := strings.TrimPrefix(taskID, RecurrenceTaskIDPrefixV1)
	if !lowerHexID(key) {
		return "", fmt.Errorf("recurrence task ID must carry a lowercase SHA-256 occurrence key")
	}
	return key, nil
}

func parseRecurrenceLocalTime(value string) (int, error) {
	if len(value) != 5 || value[2] != ':' {
		return 0, fmt.Errorf("local_time must be HH:MM")
	}
	hours, hoursOK := parseCanonicalTwoDigits(value[0:2])
	minutes, minutesOK := parseCanonicalTwoDigits(value[3:5])
	if !hoursOK || !minutesOK || hours > 23 || minutes > 59 {
		return 0, fmt.Errorf("local_time must be a 24-hour HH:MM time")
	}
	return hours*60 + minutes, nil
}

func parseCanonicalTwoDigits(value string) (int, bool) {
	if len(value) != 2 || value[0] < '0' || value[0] > '9' || value[1] < '0' || value[1] > '9' {
		return 0, false
	}
	return int(value[0]-'0')*10 + int(value[1]-'0'), true
}

// recurrenceLocation resolves a canonical IANA zone name. "Local" is refused
// because it names the reader's machine rather than a place, so the same signed
// schedule would fire at a different instant for every reader.
func recurrenceLocation(name string) (*time.Location, error) {
	if name == "" {
		return nil, fmt.Errorf("time_zone is required")
	}
	if name != strings.TrimSpace(name) {
		return nil, fmt.Errorf("time_zone must not carry surrounding whitespace")
	}
	if name == "Local" {
		return nil, fmt.Errorf("time_zone must name an IANA zone, not the reader's local zone")
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("time_zone %q is not a known IANA zone", name)
	}
	if location.String() != name {
		return nil, fmt.Errorf("time_zone %q is not canonically named", name)
	}
	return location, nil
}

func isoWeekday(day time.Time) int {
	weekday := int(day.Weekday())
	if weekday == 0 {
		return 7
	}
	return weekday
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, -1).Day()
}
