package indexer

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/search"
)

const intakeSuggestionSubmitter = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type suggestionIntake struct {
	coordinate string
	eventID    string
}

func putSuggestionIntake(t *testing.T, store indexstore.Store, title, body, linkedTask string) suggestionIntake {
	t.Helper()
	ctx := context.Background()
	owner, err := protocol.RepositoryCoordinateOwner(testRepository)
	if err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, testRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	request, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: testRepository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: intakeSuggestionSubmitter},
		Title:     title, Body: body,
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(intakeSuggestionSubmitter, testRepository, request.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	eventID := strings.Repeat("1", 64)
	revision, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
		Coordinate: coordinate, ProjectionGeneration: liveGenerationID, Request: request,
		EventID: eventID, Author: intakeSuggestionSubmitter, CreatedAt: 1_700_000_000,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	triage, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: liveGenerationID, HasRequest: true,
		CurrentEventID: eventID, Submitter: intakeSuggestionSubmitter, SubmittedAt: 1_700_000_000,
		State: protocol.IntakeStateNew, Disposition: protocol.IntakeDispositionAdmitted,
		BaselineDisposition: protocol.IntakeDispositionAdmitted, LinkedTask: linkedTask,
		EvidenceCompleteness: intake.Completeness{RequestObserved: true, AdmissionResolved: true,
			ConfigurationResolved: true, DecisionsSettled: true},
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutIntakeRequestRevision(ctx, revision); err != nil {
			return err
		}
		_, err := tx.ReplaceIntakeTriageProjection(ctx, triage, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return suggestionIntake{coordinate: coordinate, eventID: eventID}
}

// The intake-side surface is the task-to-task scorer read one-sidedly, so what
// this proves is the wiring: the right document goes in, the frozen comparison
// comes out, the corpus is blocked and bounded, evidence travels, and the
// answer decides nothing.
func TestSuggestIntakeDuplicatesRanksBoundsAndCitesEvidence(t *testing.T) {
	ctx := context.Background()
	_, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	putDuplicateTestTasks(t, store,
		duplicateTestTask{id: "t-exact", title: "Docs build fails"},
		duplicateTestTask{id: "t-near", title: "docs build fails badly"},
		duplicateTestTask{id: "t-unrelated", title: "completely different subject matter"},
	)
	putCompleteReadCoverage(t, store)
	subject := putSuggestionIntake(t, store, "docs build fails", "", "")

	result, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{Repository: testRepository, Intake: subject.coordinate})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Found || !result.RequestObserved || result.IntakeEventID != subject.eventID {
		t.Fatalf("result=%#v", result)
	}
	if result.ScoringVersion != search.DuplicateScoringVersion || result.ThresholdPPM != intake.DefaultDuplicateSuggestionThresholdPPM {
		t.Fatalf("scoring identity=%q threshold=%d", result.ScoringVersion, result.ThresholdPPM)
	}
	if !result.Evidence.Authoritative || result.Evidence.GenerationID == "" {
		t.Fatalf("evidence=%#v", result.Evidence)
	}
	if len(result.Candidates) != 2 {
		t.Fatalf("candidate count=%d", len(result.Candidates))
	}
	if result.Candidates[0].Task.Key.TaskID != "t-exact" ||
		result.Candidates[0].Classification != search.DuplicateExactTitle ||
		result.Candidates[0].ScorePPM != search.DuplicateScoreMaxPPM {
		t.Fatalf("first candidate=%#v", result.Candidates[0])
	}
	if result.Candidates[1].Task.Key.TaskID != "t-near" ||
		result.Candidates[1].Classification != search.DuplicateLexical ||
		result.Candidates[1].ScorePPM >= search.DuplicateScoreMaxPPM {
		t.Fatalf("second candidate=%#v", result.Candidates[1])
	}
	// The unrelated task shares one common word and never becomes a candidate:
	// it is not merely ranked last, it is not offered at any threshold.
	for _, candidate := range result.Candidates {
		if candidate.Task.Key.TaskID == "t-unrelated" {
			t.Fatal("a task sharing one word is not a duplicate hint")
		}
	}

	// A stricter threshold silences the near match while leaving the exact one,
	// which is what proves the threshold is doing the withholding rather than
	// the scorer's own eligibility floor.
	strict, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{
		Repository: testRepository, Intake: subject.coordinate, ThresholdPPM: 900_000})
	if err != nil {
		t.Fatal(err)
	}
	if len(strict.Candidates) != 1 || strict.Candidates[0].Task.Key.TaskID != "t-exact" || strict.ThresholdPPM != 900_000 {
		t.Fatalf("strict=%#v", strict.Candidates)
	}

	bounded, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{
		Repository: testRepository, Intake: subject.coordinate, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded.Candidates) != 1 || bounded.Candidates[0].Task.Key.TaskID != "t-exact" {
		t.Fatalf("bounded=%#v", bounded.Candidates)
	}
}

// A request that already became a task must not be told it duplicates the task
// it became. That answer is already signed.
func TestSuggestIntakeDuplicatesExcludesTheTaskTheRequestAlreadyBecame(t *testing.T) {
	ctx := context.Background()
	_, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	putDuplicateTestTasks(t, store,
		duplicateTestTask{id: "t-exact", title: "Docs build fails"},
		duplicateTestTask{id: "t-other", title: "Docs build fails"},
	)
	putCompleteReadCoverage(t, store)
	subject := putSuggestionIntake(t, store, "docs build fails", "", "t-exact")

	result, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{Repository: testRepository, Intake: subject.coordinate})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Candidates) != 1 || result.Candidates[0].Task.Key.TaskID != "t-other" {
		t.Fatalf("candidates=%#v", result.Candidates)
	}
}

func TestSuggestIntakeDuplicatesSeparatesAbsenceFromUnobservedRequest(t *testing.T) {
	ctx := context.Background()
	_, store := newTestIndexer(t, &testAuthorizer{result: allowAuthorization()}, nil, nil)
	putDuplicateTestTasks(t, store, duplicateTestTask{id: "t-exact", title: "Docs build fails"})
	putCompleteReadCoverage(t, store)

	absent, err := protocol.IntakeRequestCoordinate(intakeSuggestionSubmitter, testRepository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	missing, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{Repository: testRepository, Intake: absent})
	if err != nil {
		t.Fatal(err)
	}
	// Absence still carries evidence: "no such intake here" only means
	// something beside what this workspace actually holds.
	if missing.Found || missing.RequestObserved || len(missing.Candidates) != 0 || missing.Evidence.GenerationID == "" {
		t.Fatalf("missing=%#v", missing)
	}

	if _, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{Repository: testRepository, Intake: "not-a-coordinate"}); err == nil {
		t.Fatal("an unparseable coordinate must be refused")
	}
	other := strings.Replace(testRepository, "manifest/repo", "manifest/other", 1)
	if _, err := SuggestIntakeDuplicates(ctx, store, IntakeDuplicateSuggestionQuery{Repository: other, Intake: absent}); err == nil {
		t.Fatal("an intake belonging to another repository must be refused rather than answered")
	}
	if _, err := SuggestIntakeDuplicates(ctx, nil, IntakeDuplicateSuggestionQuery{Repository: testRepository, Intake: absent}); err == nil {
		t.Fatal("a missing store must be refused")
	}
}
