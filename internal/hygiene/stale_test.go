package hygiene

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var staleEvaluatedAt = time.Unix(1_000_000_000, 0).UTC()

func staleCutoff(days int) int64 {
	return staleEvaluatedAt.Add(-time.Duration(days) * staleDay).Unix()
}

func TestStaleAppliesFrozenCutoffStatusAndActivityRules(t *testing.T) {
	cutoff := staleCutoff(DefaultStaleDays)
	older := cutoff - 1
	newer := cutoff + 1
	future := staleEvaluatedAt.Unix() + 100
	zero := int64(0)

	store := newFakeStore(t,
		// Inclusive equality: activity exactly at the cutoff is stale.
		fixtureTask{State: protocol.TaskStateV3{ID: "a-boundary", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &cutoff}},
		// One second after the cutoff is fresh.
		fixtureTask{State: protocol.TaskStateV3{ID: "b-fresh", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &newer}},
		// Unix zero is a valid timestamp and is normally stale.
		fixtureTask{State: protocol.TaskStateV3{ID: "c-unix-zero", Status: "active", StatusCategory: protocol.StatusStarted, UpdatedAt: &zero}},
		// No canonical timestamp at all.
		fixtureTask{State: protocol.TaskStateV3{ID: "d-unknown", Status: "blocked", StatusCategory: protocol.StatusStarted}},
		// A future timestamp is a warning, never staleness evidence.
		fixtureTask{State: protocol.TaskStateV3{ID: "e-future", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &future}},
		// The later of update and accepted operation wins in both directions.
		fixtureTask{State: protocol.TaskStateV3{ID: "f-operation-wins", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &older}, OperationAt: &newer},
		fixtureTask{State: protocol.TaskStateV3{ID: "g-update-wins", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &newer}, OperationAt: &older},
		fixtureTask{State: protocol.TaskStateV3{ID: "h-both", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &cutoff}, OperationAt: &cutoff},
		// Created-at is used only when both primary timestamps are absent.
		fixtureTask{State: protocol.TaskStateV3{ID: "i-created-fallback", Status: "deferred", StatusCategory: protocol.StatusBacklog, CreatedAt: &older}},
		// Normalization maps In-Progress onto the qualifying in_progress status.
		fixtureTask{State: protocol.TaskStateV3{ID: "j-normalized", Status: "In-Progress", StatusCategory: protocol.StatusStarted, UpdatedAt: &older}},
		// Non-qualifying, terminal, and administratively excluded tasks.
		fixtureTask{State: protocol.TaskStateV3{ID: "k-triage", Status: "triage", StatusCategory: protocol.StatusTriage, UpdatedAt: &older}},
		fixtureTask{State: protocol.TaskStateV3{ID: "l-closed", Status: "closed", StatusCategory: protocol.StatusCompleted, UpdatedAt: &older}},
		fixtureTask{State: protocol.TaskStateV3{ID: "m-canceled", Status: "open", StatusCategory: protocol.StatusCanceled, UpdatedAt: &older}},
		fixtureTask{State: protocol.TaskStateV3{ID: "n-deleted", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &older, DeletedAt: &older}},
		fixtureTask{State: protocol.TaskStateV3{ID: "o-archived", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &older, ArchivedAt: &older}},
		fixtureTask{State: protocol.TaskStateV3{ID: "p-purged", Status: "purged", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &older}},
	)

	report, err := Service{Store: store}.Stale(context.Background(), StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportFail || report.Days != DefaultStaleDays || report.CutoffAt != cutoff {
		t.Fatalf("report status=%s days=%d cutoff=%d want fail/%d/%d", report.Status, report.Days, report.CutoffAt, DefaultStaleDays, cutoff)
	}
	if !report.Evidence.Authoritative || report.Evidence.IndexProofToken == "" || report.Evidence.TaskCount != 16 {
		t.Fatalf("evidence=%#v", report.Evidence)
	}
	// Qualifying, non-excluded tasks only: 16 fixtures minus triage, closed,
	// canceled, deleted, archived, and purged.
	if report.EvaluatedTasks != 10 {
		t.Fatalf("evaluated tasks = %d, want 10", report.EvaluatedTasks)
	}

	wantFindings := []struct {
		taskID string
		reason StaleReason
		source ActivitySource
	}{
		{"a-boundary", StaleOlderThanCutoff, ActivityFromUpdatedAt},
		{"c-unix-zero", StaleOlderThanCutoff, ActivityFromUpdatedAt},
		{"d-unknown", StaleActivityUnknown, ActivityUnknown},
		{"h-both", StaleOlderThanCutoff, ActivityFromBoth},
		{"i-created-fallback", StaleOlderThanCutoff, ActivityFromCreatedAtFallback},
		{"j-normalized", StaleOlderThanCutoff, ActivityFromUpdatedAt},
	}
	if len(report.Findings) != len(wantFindings) {
		t.Fatalf("findings=%#v", report.Findings)
	}
	for index, want := range wantFindings {
		got := report.Findings[index]
		if got.TaskID != want.taskID || got.Reason != want.reason || got.ActivitySource != want.source || got.Severity != SeverityError {
			t.Fatalf("finding %d = %#v, want %#v", index, got, want)
		}
	}
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "activity_in_future" ||
		report.Diagnostics[0].TaskID != "e-future" || report.Diagnostics[0].Remediation != RemediationInspectTaskClock {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
}

func TestStaleHonorsExplicitDayWindow(t *testing.T) {
	oneDayCutoff := staleCutoff(1)
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &oneDayCutoff}},
	)
	report, err := Service{Store: store}.Stale(context.Background(), StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt, Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.Days != 1 || report.CutoffAt != oneDayCutoff || len(report.Findings) != 1 {
		t.Fatalf("one-day report=%#v", report)
	}
	fresh, err := Service{Store: store}.Stale(context.Background(), StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt, Days: 2})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != ReportPass || len(fresh.Findings) != 0 {
		t.Fatalf("two-day report=%#v", fresh)
	}
}

func TestStaleNormalizesEvaluationTimeToUTC(t *testing.T) {
	zone := time.FixedZone("test", 7*3600)
	store := newFakeStore(t)
	report, err := Service{Store: store}.Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt.In(zone)})
	if err != nil {
		t.Fatal(err)
	}
	if report.EvaluatedAt.Location() != time.UTC || !report.EvaluatedAt.Equal(staleEvaluatedAt) {
		t.Fatalf("evaluated at = %s", report.EvaluatedAt)
	}
	if report.Status != ReportPass {
		t.Fatalf("empty repository status = %s, want pass", report.Status)
	}
}

func TestStaleRejectsInvalidRequests(t *testing.T) {
	store := newFakeStore(t)
	service := Service{Store: store}
	if _, err := service.Stale(context.Background(), StaleRequest{Repository: fakeRepository}); err == nil {
		t.Fatal("missing evaluation time was accepted")
	}
	for _, days := range []int{-1, MaxStaleDays + 1} {
		if _, err := service.Stale(context.Background(),
			StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt, Days: days}); err == nil {
			t.Fatalf("days %d was accepted", days)
		}
	}
	if _, err := service.Stale(context.Background(), StaleRequest{EvaluatedAt: staleEvaluatedAt}); err == nil {
		t.Fatal("missing repository was accepted")
	}
}

func TestStaleReportsIncompleteEvidenceInsteadOfPass(t *testing.T) {
	store := newFakeStore(t)
	store.coverage = nil
	report, err := Service{Store: store}.Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete || report.Evidence.Authoritative || len(report.Findings) != 0 {
		t.Fatalf("incomplete report=%#v", report)
	}
}

func TestStaleRefusesUnusableGenerations(t *testing.T) {
	missing := newFakeStore(t)
	missing.missing = true
	if _, err := (Service{Store: missing}).Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt}); !errors.Is(err, indexstore.ErrRevisionUnavailable) {
		t.Fatalf("missing generation error = %v", err)
	}
	staging := newFakeStore(t)
	staging.status = indexstore.GenerationStaging
	if _, err := (Service{Store: staging}).Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt}); !errors.Is(err, indexstore.ErrRevisionUnavailable) {
		t.Fatalf("staging generation error = %v", err)
	}
}

func TestStaleSurfacesScanLimitInsteadOfPartialResults(t *testing.T) {
	updated := staleCutoff(DefaultStaleDays) - 1
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &updated}},
		fixtureTask{State: protocol.TaskStateV3{ID: "b", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &updated}},
	)
	_, err := Service{Store: store, Limits: Limits{MaxTasks: 1}}.Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt})
	if !errors.Is(err, indexstore.ErrHygieneScanLimit) {
		t.Fatalf("scan limit error = %v", err)
	}
}

func TestStaleRejectsActivityIdentityDrift(t *testing.T) {
	updated := staleCutoff(DefaultStaleDays)
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &updated}},
	)
	store.activity[0].ProjectionRevision = "forged"
	_, err := Service{Store: store}.Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("identity drift error = %v", err)
	}
	store.activity = store.activity[:0]
	_, err = Service{Store: store}.Stale(context.Background(),
		StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("activity cardinality error = %v", err)
	}
}

func TestIndexProofTokenTracksObservedProjections(t *testing.T) {
	updated := staleCutoff(DefaultStaleDays)
	first := newFakeStore(t, fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &updated}})
	second := newFakeStore(t, fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "open", StatusCategory: protocol.StatusUnstarted, UpdatedAt: &updated}})
	third := newFakeStore(t, fixtureTask{State: protocol.TaskStateV3{ID: "a", Status: "blocked", StatusCategory: protocol.StatusStarted, UpdatedAt: &updated}})
	request := StaleRequest{Repository: fakeRepository, EvaluatedAt: staleEvaluatedAt}
	left, err := Service{Store: first}.Stale(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	right, err := Service{Store: second}.Stale(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := Service{Store: third}.Stale(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if left.Evidence.IndexProofToken != right.Evidence.IndexProofToken {
		t.Fatal("identical repository states produced different proof tokens")
	}
	if left.Evidence.IndexProofToken == changed.Evidence.IndexProofToken {
		t.Fatal("a changed projection revision did not change the proof token")
	}
}

func TestDeriveActivitySelectsTheLaterCanonicalTimestamp(t *testing.T) {
	for _, testCase := range []struct {
		name                        string
		updated, operation, created *int64
		wantValue                   *int64
		wantSource                  ActivitySource
	}{
		{"update-wins", seconds(20), seconds(10), seconds(1), seconds(20), ActivityFromUpdatedAt},
		{"operation-wins", seconds(10), seconds(20), seconds(1), seconds(20), ActivityFromOperation},
		{"equal", seconds(10), seconds(10), seconds(1), seconds(10), ActivityFromBoth},
		{"update-only", seconds(10), nil, seconds(1), seconds(10), ActivityFromUpdatedAt},
		{"operation-only", nil, seconds(10), seconds(1), seconds(10), ActivityFromOperation},
		{"created-fallback", nil, nil, seconds(1), seconds(1), ActivityFromCreatedAtFallback},
		{"unix-zero-is-a-value", seconds(0), nil, seconds(5), seconds(0), ActivityFromUpdatedAt},
		{"unknown", nil, nil, nil, nil, ActivityUnknown},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got := deriveActivity(testCase.updated, testCase.operation, testCase.created)
			if got.Source != testCase.wantSource {
				t.Fatalf("source = %s, want %s", got.Source, testCase.wantSource)
			}
			switch {
			case testCase.wantValue == nil && got.LastActivityAt != nil:
				t.Fatalf("value = %d, want nil", *got.LastActivityAt)
			case testCase.wantValue != nil && (got.LastActivityAt == nil || *got.LastActivityAt != *testCase.wantValue):
				t.Fatalf("value = %v, want %d", got.LastActivityAt, *testCase.wantValue)
			}
		})
	}
}
