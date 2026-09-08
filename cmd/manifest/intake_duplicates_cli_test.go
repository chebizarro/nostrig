package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const cliIntakeSubmitter = "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420"

// seedCLIIntake writes one projected intake request into an existing indexed
// fixture, in that fixture's own active generation.
func seedCLIIntake(t *testing.T, path, title, body string) string {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner, err := protocol.RepositoryCoordinateOwner(cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, cliHistoryRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	request, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: cliHistoryRepository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("c", 64),
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: cliIntakeSubmitter},
		Title:     title, Body: body,
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(cliIntakeSubmitter, cliHistoryRepository, request.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	eventID := strings.Repeat("1", 64)
	var generation string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, cliHistoryRepository)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("the indexed fixture has no active generation")
		}
		generation = active
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		revision, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
			Coordinate: coordinate, ProjectionGeneration: generation, Request: request,
			EventID: eventID, Author: cliIntakeSubmitter, CreatedAt: 1_700_000_000,
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		triage, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
			Coordinate: coordinate, ProjectionGeneration: generation, HasRequest: true,
			CurrentEventID: eventID, Submitter: cliIntakeSubmitter, SubmittedAt: 1_700_000_000,
			State: protocol.IntakeStateNew, Disposition: protocol.IntakeDispositionAdmitted,
			BaselineDisposition: protocol.IntakeDispositionAdmitted,
			EvidenceCompleteness: intake.Completeness{RequestObserved: true, AdmissionResolved: true,
				ConfigurationResolved: true, DecisionsSettled: true},
			Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		if err := tx.PutIntakeRequestRevision(ctx, revision); err != nil {
			return err
		}
		_, err = tx.ReplaceIntakeTriageProjection(ctx, triage, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func TestIntakeSuggestDuplicatesCLIEmitsAdvisoryCandidatesAndEvidence(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)
	coordinate := seedCLIIntake(t, fixture.path, "Needle task", "")

	output, err := runHistoryCLI(t, "intake", "suggest-duplicates", coordinate, "--json",
		"--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	var envelope intakeSuggestDuplicatesEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%q err=%v", output, err)
	}
	if envelope.Schema != intakeSuggestDuplicatesSchema || envelope.Intake != coordinate ||
		!envelope.Found || !envelope.RequestObserved || !envelope.Evidence.Authoritative {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.ScoringVersion != "lexical-duplicate-v1" || envelope.ThresholdPPM != intake.DefaultDuplicateSuggestionThresholdPPM ||
		envelope.Limit != intake.DefaultDuplicateSuggestionLimit {
		t.Fatalf("scoring identity=%q threshold=%d limit=%d", envelope.ScoringVersion, envelope.ThresholdPPM, envelope.Limit)
	}
	// The payload says what the surface is, so a machine consumer cannot read
	// these rows as a decision without reading the word "suggestion" first.
	if envelope.Advisory != intakeSuggestAdvisory || !strings.Contains(envelope.Accept, "triage merge") {
		t.Fatalf("advisory=%q accept=%q", envelope.Advisory, envelope.Accept)
	}
	if len(envelope.Candidates) != 2 ||
		envelope.Candidates[0].Task.Task.ID != "task-four" || envelope.Candidates[1].Task.Task.ID != "task-one" {
		t.Fatalf("candidates=%#v", envelope.Candidates)
	}
	for _, candidate := range envelope.Candidates {
		if candidate.Classification != "exact_title" || candidate.ScorePPM != 1_000_000 {
			t.Fatalf("candidate=%#v", candidate)
		}
	}

	text, err := runHistoryCLI(t, "intake", "suggest-duplicates", coordinate,
		"--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "# "+intakeSuggestAdvisory) ||
		!strings.Contains(text, "score_ppm\tclassification\tshared_terms\ttask_id\tstatus\ttitle\n") ||
		!strings.Contains(text, "1000000\texact_title\t2\ttask-four\topen\tNeedle task") {
		t.Fatalf("text=%q", text)
	}
}

func TestIntakeSuggestDuplicatesCLIStaysSilentAndQualifiesEvidence(t *testing.T) {
	fixture := seedCLIHistoryIndex(t, true)
	// Words the corpus does not share. Silence is the default answer, and it is
	// an answer rather than a failure.
	coordinate := seedCLIIntake(t, fixture.path, "Rotate the signing key ceremony", "quarterly custody rehearsal")
	output, err := runHistoryCLI(t, "intake", "suggest-duplicates", coordinate, "--json",
		"--index-db", fixture.path, "--repo-addr", cliHistoryRepository)
	if err != nil {
		t.Fatal(err)
	}
	var envelope intakeSuggestDuplicatesEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Found || len(envelope.Candidates) != 0 {
		t.Fatalf("an unrelated request produced %#v", envelope.Candidates)
	}

	// The repository anchor is read from the coordinate when none is named, and
	// a bad threshold is a usage error rather than an empty answer.
	if _, err := runHistoryCLI(t, "intake", "suggest-duplicates", coordinate, "--json", "--index-db", fixture.path); err != nil {
		t.Fatalf("coordinate-anchored read err=%v", err)
	}
	for _, threshold := range []string{"0", "1.000001", "75%", "-0.5"} {
		if _, err := runHistoryCLI(t, "intake", "suggest-duplicates", coordinate, "--threshold", threshold,
			"--index-db", fixture.path, "--repo-addr", cliHistoryRepository); commandErrorExitCode(err) != exitUsage {
			t.Errorf("threshold %q exit=%d err=%v", threshold, commandErrorExitCode(err), err)
		}
	}

	incomplete := seedCLIHistoryIndex(t, false)
	incompleteCoordinate := seedCLIIntake(t, incomplete.path, "Needle task", "")
	_, err = runHistoryCLI(t, "intake", "suggest-duplicates", incompleteCoordinate,
		"--index-db", incomplete.path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitIncomplete || !errors.Is(err, indexstore.ErrHistoryIncomplete) {
		t.Fatalf("incomplete exit=%d err=%v", commandErrorExitCode(err), err)
	}
	if _, err := runHistoryCLI(t, "intake", "suggest-duplicates", incompleteCoordinate, "--allow-incomplete",
		"--index-db", incomplete.path, "--repo-addr", cliHistoryRepository); err != nil {
		t.Fatalf("explicitly qualified incomplete read err=%v", err)
	}
}
