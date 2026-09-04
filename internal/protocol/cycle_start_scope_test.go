package protocol

import (
	"strings"
	"testing"
	"time"
)

func startScopeFixture(t *testing.T) CycleStartScopeV1 {
	t.Helper()
	author := strings.Repeat("a", 64)
	repository := "30617:" + author + ":manifest"
	coordinate, err := CycleCoordinate(author, repository, "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	estimate := int32(5)
	return CycleStartScopeV1{
		Schema: SchemaCycleStartScopeV1, Repository: repository, CycleCoordinate: coordinate,
		CycleEventID: strings.Repeat("b", 64), StartInstant: 1_767_571_200,
		EvidenceGeneration: "live-v1",
		TaskFacts: []CycleStartTaskFactV1{
			{TaskID: "task-2", MemberAtStart: true, StartCategory: StatusUnstarted, StartEstimate: &estimate,
				StartEventID: strings.Repeat("d", 64), DepartedEventID: strings.Repeat("e", 64)},
			{TaskID: "task-1", MemberAtStart: true, MemberAtClose: true, StartCategory: StatusStarted},
		},
		StartScope: CycleScopeAggregateV1{
			Tasks: 2, EstimatedTasks: 1, Points: 5,
			Categories: startScopeCategories(map[StatusCategory][3]int64{
				StatusUnstarted: {1, 1, 5}, StatusStarted: {1, 0, 0},
			}),
		},
		DepartedScope: CycleScopeAggregateV1{
			Tasks: 1, EstimatedTasks: 1, Points: 5,
			Categories: startScopeCategories(map[StatusCategory][3]int64{StatusUnstarted: {1, 1, 5}}),
		},
		EvidenceFrontier: []string{strings.Repeat("1", 64), strings.Repeat("2", 64)},
	}
}

func startScopeCategories(values map[StatusCategory][3]int64) []CycleCategoryCountV1 {
	out := make([]CycleCategoryCountV1, 0, len(CycleStatusCategories()))
	for _, category := range CycleStatusCategories() {
		bucket := values[category]
		out = append(out, CycleCategoryCountV1{
			Category: category, Tasks: int32(bucket[0]), EstimatedTasks: int32(bucket[1]), Points: bucket[2],
		})
	}
	return out
}

// The extension arrives under its own schema name, as §5.3.3 requires, and the
// canonicalizer refuses anything else: a record that presented itself as a
// close snapshot would be a start-instant measurement wearing a cutoff
// measurement's name.
func TestCycleStartScopeRequiresItsOwnSchema(t *testing.T) {
	record := startScopeFixture(t)
	record.Schema = SchemaCycleV1
	if _, err := CanonicalCycleStartScopeV1(record); err == nil {
		t.Fatal("a start scope claiming the cycle schema was accepted")
	}
}

func TestCycleStartScopeCanonicalizesAndDigests(t *testing.T) {
	canonical, err := CanonicalCycleStartScopeV1(startScopeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(canonical.TaskFacts) != 2 || canonical.TaskFacts[0].TaskID != "task-1" {
		t.Fatalf("facts are not sorted by task id: %+v", canonical.TaskFacts)
	}
	if canonical.EvidenceFrontierDigest != FrontierDigest(canonical.EvidenceFrontier) {
		t.Fatal("frontier digest does not describe the frontier")
	}
	expected, err := CycleStartScopeFactsDigest(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if canonical.FactsDigest != expected {
		t.Fatal("facts digest does not describe the record")
	}

	// The generation names a local projection, so two workspaces holding the
	// same events must still agree on the digest.
	elsewhere := canonical
	elsewhere.EvidenceGeneration = "rebuild-abcdef012345-1700000000000000000"
	again, err := CanonicalCycleStartScopeV1(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if again.FactsDigest != canonical.FactsDigest {
		t.Fatal("the facts digest depends on a workspace-local generation name")
	}
}

// The record enumerates a cycle's start membership. A fact that denies
// membership at the start instant is padding, and padding a denominator is
// exactly the failure this evidence exists to prevent.
func TestCycleStartScopeRefusesNonMembersAndDuplicates(t *testing.T) {
	record := startScopeFixture(t)
	record.TaskFacts[0].MemberAtStart = false
	if _, err := CanonicalCycleStartScopeV1(record); err == nil {
		t.Fatal("a non-member fact was accepted")
	}

	duplicated := startScopeFixture(t)
	duplicated.TaskFacts[0].TaskID = duplicated.TaskFacts[1].TaskID
	if _, err := CanonicalCycleStartScopeV1(duplicated); err == nil {
		t.Fatal("a repeated task was accepted")
	}

	contradictory := startScopeFixture(t)
	contradictory.TaskFacts[1].DepartedEventID = strings.Repeat("f", 64)
	if _, err := CanonicalCycleStartScopeV1(contradictory); err == nil {
		t.Fatal("a task both present at close and departed was accepted")
	}
}

// A cycle boundary is a working day in the cycle's own zone, so the instant a
// replay stops at is midnight local to the cycle rather than midnight UTC. Two
// cycles with the same start date in different zones start at different
// instants, and a replay that ignored that would measure the wrong day.
func TestCycleStartInstantResolvesInTheCyclesOwnZone(t *testing.T) {
	payload := CycleV1{TimeZone: "UTC", StartDate: "2026-01-05"}
	utc, err := CycleStartInstant(payload)
	if err != nil {
		t.Fatal(err)
	}
	if utc.Unix() != time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("utc start = %s", utc)
	}
	payload.TimeZone = "America/Vancouver"
	local, err := CycleStartInstant(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !local.After(utc) {
		t.Fatalf("a zone behind UTC must start later: %s vs %s", local, utc)
	}
	payload.TimeZone = "Local"
	if _, err := CycleStartInstant(payload); err == nil {
		t.Fatal("a cycle may not start in the reader's own zone")
	}
}
