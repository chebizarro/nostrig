package protocol

import (
	"strings"
	"testing"
	"time"
)

func testSchedule() RecurrenceScheduleV1 {
	return RecurrenceScheduleV1{
		Enabled: true, Frequency: RecurrenceDaily, Interval: 1,
		StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "America/New_York",
		Count: int32Ptr(3), Missed: RecurrenceMissedCatchUp,
	}
}

func TestRecurrenceScheduleValidationMatrix(t *testing.T) {
	if _, err := CanonicalRecurrenceScheduleV1(testSchedule()); err != nil {
		t.Fatalf("the base schedule must be valid: %v", err)
	}
	cases := map[string]func(*RecurrenceScheduleV1){
		"unknown frequency": func(s *RecurrenceScheduleV1) { s.Frequency = "hourly" },
		"zero interval":     func(s *RecurrenceScheduleV1) { s.Interval = 0 },
		"daily interval too big": func(s *RecurrenceScheduleV1) {
			s.Interval = MaxRecurrenceDailyInterval + 1
		},
		"weekly interval too big": func(s *RecurrenceScheduleV1) {
			s.Frequency = RecurrenceWeekly
			s.Weekdays = []int32{1}
			s.Interval = MaxRecurrenceWeeklyInterval + 1
		},
		"monthly interval too big": func(s *RecurrenceScheduleV1) {
			s.Frequency = RecurrenceMonthly
			s.Interval = MaxRecurrenceMonthlyInterval + 1
		},
		"sloppy start date":  func(s *RecurrenceScheduleV1) { s.StartDate = "2026-1-01" },
		"bad local time":     func(s *RecurrenceScheduleV1) { s.LocalTime = "9:00" },
		"out-of-range time":  func(s *RecurrenceScheduleV1) { s.LocalTime = "24:00" },
		"local zone":         func(s *RecurrenceScheduleV1) { s.TimeZone = "Local" },
		"unknown zone":       func(s *RecurrenceScheduleV1) { s.TimeZone = "Mars/Olympus" },
		"weekdays on daily":  func(s *RecurrenceScheduleV1) { s.Weekdays = []int32{1} },
		"weekly no weekdays": func(s *RecurrenceScheduleV1) { s.Frequency = RecurrenceWeekly },
		"weekday out of range": func(s *RecurrenceScheduleV1) {
			s.Frequency = RecurrenceWeekly
			s.Weekdays = []int32{0}
		},
		"repeated weekday": func(s *RecurrenceScheduleV1) {
			s.Frequency = RecurrenceWeekly
			s.Weekdays = []int32{3, 3}
		},
		"two terminations": func(s *RecurrenceScheduleV1) { s.EndDate = "2026-02-01" },
		"no termination":   func(s *RecurrenceScheduleV1) { s.Count = nil },
		"count too large":  func(s *RecurrenceScheduleV1) { s.Count = int32Ptr(MaxRecurrenceCount + 1) },
		"count zero":       func(s *RecurrenceScheduleV1) { s.Count = int32Ptr(0) },
		"end before start": func(s *RecurrenceScheduleV1) { s.Count = nil; s.EndDate = "2025-12-31" },
		"end beyond horizon": func(s *RecurrenceScheduleV1) {
			s.Count = nil
			s.EndDate = "2040-01-01"
		},
		"unknown missed policy": func(s *RecurrenceScheduleV1) { s.Missed = "ignore" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			schedule := testSchedule()
			mutate(&schedule)
			if _, err := CanonicalRecurrenceScheduleV1(schedule); err == nil {
				t.Fatalf("%s must be refused", name)
			}
		})
	}

	unsorted := testSchedule()
	unsorted.Frequency = RecurrenceWeekly
	unsorted.Weekdays = []int32{5, 1, 3}
	canonical, err := CanonicalRecurrenceScheduleV1(unsorted)
	if err != nil {
		t.Fatal(err)
	}
	if len(canonical.Weekdays) != 3 || canonical.Weekdays[0] != 1 || canonical.Weekdays[2] != 5 {
		t.Fatalf("weekdays are not canonically sorted: %v", canonical.Weekdays)
	}
	if err := ValidateRecurrenceSchedule(unsorted); err == nil {
		t.Fatal("an unsorted weekday set must be refused as non-canonical")
	}
}

func TestRecurrenceRuleRoundTrips(t *testing.T) {
	for _, schedule := range []RecurrenceScheduleV1{
		testSchedule(),
		func() RecurrenceScheduleV1 {
			s := testSchedule()
			s.Frequency = RecurrenceWeekly
			s.Weekdays = []int32{1, 4}
			s.Count = nil
			s.EndDate = "2026-06-30"
			s.Missed = RecurrenceMissedLatestOnly
			return s
		}(),
		func() RecurrenceScheduleV1 {
			s := testSchedule()
			s.Enabled = false
			s.Frequency = RecurrenceMonthly
			s.Interval = 3
			return s
		}(),
	} {
		rule, err := CanonicalRecurrenceRuleV1(schedule)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(rule, RecurrenceEvaluatorRevisionV1+";") {
			t.Fatalf("rule %q does not name its evaluator revision", rule)
		}
		parsed, err := ParseRecurrenceRuleV1(rule)
		if err != nil {
			t.Fatal(err)
		}
		rebuilt, err := CanonicalRecurrenceRuleV1(parsed)
		if err != nil {
			t.Fatal(err)
		}
		if rebuilt != rule {
			t.Fatalf("rule did not round-trip: %q vs %q", rebuilt, rule)
		}
	}
	for _, bad := range []string{
		"", "manifest.recurrence.v2;freq=daily",
		RecurrenceEvaluatorRevisionV1 + ";freq=daily;freq=weekly",
		RecurrenceEvaluatorRevisionV1 + ";unknown=1",
		RecurrenceEvaluatorRevisionV1 + ";enabled=true;freq=daily;interval=1;start=2026-01-01;time=09:00;tz=America/New_York;count=3",
		// Reordered components are a second spelling of one schedule.
		RecurrenceEvaluatorRevisionV1 + ";freq=daily;enabled=true;interval=1;start=2026-01-01;time=09:00;tz=America/New_York;count=3;missed=catch-up",
	} {
		if _, err := ParseRecurrenceRuleV1(bad); err == nil {
			t.Fatalf("rule %q must be refused", bad)
		}
	}
}

func TestRecurrenceSeriesCalendarRules(t *testing.T) {
	daily := testSchedule()
	daily.Interval = 2
	daily.Count = int32Ptr(3)
	dates, err := RecurrenceLocalDatesV1(daily)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dates, ",") != "2026-01-01,2026-01-03,2026-01-05" {
		t.Fatalf("daily series = %v", dates)
	}

	weekly := testSchedule()
	weekly.Frequency = RecurrenceWeekly
	weekly.Weekdays = []int32{1, 3} // Monday, Wednesday
	weekly.StartDate = "2026-01-01" // a Thursday
	weekly.Count = int32Ptr(4)
	dates, err = RecurrenceLocalDatesV1(weekly)
	if err != nil {
		t.Fatal(err)
	}
	// The start week's Monday and Wednesday precede the start date, so they are
	// not in the series; the series begins in the following week.
	if strings.Join(dates, ",") != "2026-01-05,2026-01-07,2026-01-12,2026-01-14" {
		t.Fatalf("weekly series = %v", dates)
	}

	monthly := testSchedule()
	monthly.Frequency = RecurrenceMonthly
	monthly.StartDate = "2026-01-31"
	monthly.Count = int32Ptr(4)
	dates, err = RecurrenceLocalDatesV1(monthly)
	if err != nil {
		t.Fatal(err)
	}
	// February, April, and June have no 31st: those months are skipped and do
	// not consume the count.
	if strings.Join(dates, ",") != "2026-01-31,2026-03-31,2026-05-31,2026-07-31" {
		t.Fatalf("monthly series = %v", dates)
	}

	leap := testSchedule()
	leap.Frequency = RecurrenceMonthly
	leap.Interval = 12
	leap.StartDate = "2028-02-29"
	leap.Count = int32Ptr(2)
	dates, err = RecurrenceLocalDatesV1(leap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dates, ",") != "2028-02-29,2032-02-29" {
		t.Fatalf("leap-day series = %v", dates)
	}

	bounded := testSchedule()
	bounded.Count = nil
	bounded.EndDate = "2026-01-03"
	dates, err = RecurrenceLocalDatesV1(bounded)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dates, ",") != "2026-01-01,2026-01-02,2026-01-03" {
		t.Fatalf("end-date series = %v; the bound is inclusive", dates)
	}
}

// The two civil-time cases Go's time.Date explicitly refuses to decide have to
// be decided here, once, or two readers of one signed schedule compute two
// different instants for the same occurrence.
func TestRecurrenceResolvesDaylightSavingBoundaries(t *testing.T) {
	gap := testSchedule()
	gap.LocalTime = "02:30"
	// 2026-03-08 02:30 does not exist in America/New_York.
	instant, err := ResolveRecurrenceInstantV1(gap, "2026-03-08")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC).Unix()
	if instant != want {
		t.Fatalf("spring-forward instant = %d, want %d (03:30 EDT, shifted forward by the exact gap)", instant, want)
	}

	fold := testSchedule()
	fold.LocalTime = "01:30"
	// 2026-11-01 01:30 happens twice in America/New_York.
	instant, err = ResolveRecurrenceInstantV1(fold, "2026-11-01")
	if err != nil {
		t.Fatal(err)
	}
	want = time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC).Unix()
	if instant != want {
		t.Fatalf("fall-back instant = %d, want %d (01:30 EDT, the earlier of the two)", instant, want)
	}

	ordinary := testSchedule()
	instant, err = ResolveRecurrenceInstantV1(ordinary, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	want = time.Date(2026, 1, 1, 14, 0, 0, 0, time.UTC).Unix()
	if instant != want {
		t.Fatalf("ordinary instant = %d, want %d", instant, want)
	}

	utc := testSchedule()
	utc.TimeZone = "UTC"
	instant, err = ResolveRecurrenceInstantV1(utc, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if instant != time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("UTC instant = %d", instant)
	}
}

func TestRecurrenceOccurrenceIdentityIsDeterministic(t *testing.T) {
	coordinate, err := TemplateCoordinate(workflowTestSigner, templateTestRepository(), "weekly-report")
	if err != nil {
		t.Fatal(err)
	}
	key, err := RecurrenceOccurrenceKeyV1(coordinate, workflowTestEvent, 1767276000, 0)
	if err != nil {
		t.Fatal(err)
	}
	again, err := RecurrenceOccurrenceKeyV1(coordinate, workflowTestEvent, 1767276000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if key != again || len(key) != 64 {
		t.Fatalf("occurrence key is not a stable digest: %q vs %q", key, again)
	}

	other, err := TemplateCoordinate(workflowTestSigner, templateTestRepository(), "weekly-reports")
	if err != nil {
		t.Fatal(err)
	}
	variants := map[string]func() (string, error){
		"different coordinate": func() (string, error) {
			return RecurrenceOccurrenceKeyV1(other, workflowTestEvent, 1767276000, 0)
		},
		"different revision": func() (string, error) {
			return RecurrenceOccurrenceKeyV1(coordinate, strings.Repeat("4", 64), 1767276000, 0)
		},
		"different instant": func() (string, error) {
			return RecurrenceOccurrenceKeyV1(coordinate, workflowTestEvent, 1767276001, 0)
		},
		"different index": func() (string, error) {
			return RecurrenceOccurrenceKeyV1(coordinate, workflowTestEvent, 1767276000, 1)
		},
	}
	for name, build := range variants {
		candidate, err := build()
		if err != nil {
			t.Fatal(err)
		}
		if candidate == key {
			t.Fatalf("%s produced the same occurrence key", name)
		}
	}

	taskID, err := RecurrenceTaskIDV1(key)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := ParseRecurrenceTaskIDV1(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if recovered != key {
		t.Fatalf("task id did not round-trip: %q", taskID)
	}
	if _, err := ParseRecurrenceTaskIDV1("bd-123"); err == nil {
		t.Fatal("an ordinary task id must not parse as a recurrence instance")
	}
	for _, bad := range []struct {
		coordinate, event string
		index             int32
	}{
		{"not-a-coordinate", workflowTestEvent, 0},
		{coordinate, "NOTHEX", 0},
		{coordinate, workflowTestEvent, -1},
	} {
		if _, err := RecurrenceOccurrenceKeyV1(bad.coordinate, bad.event, 1, bad.index); err == nil {
			t.Fatalf("malformed occurrence identity %v must be refused", bad)
		}
	}
}
