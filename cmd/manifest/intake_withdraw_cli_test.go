package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/intake"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func seedIntakeWithdrawalSubject(t *testing.T, fixture teamPolicyCLIFixture, submitter string, disposition protocol.IntakeDispositionV1, completeness indexstore.Completeness) (string, []string) {
	t.Helper()
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, fixture.repository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	frontier := []string{strings.Repeat("4", 64), strings.Repeat("5", 64)}
	record, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: "live-v1",
		HasRequest: true, CurrentEventID: strings.Repeat("6", 64), Submitter: submitter, SubmittedAt: 100,
		RetainedRevisions:   []string{strings.Repeat("6", 64)},
		BaselineDisposition: disposition, Disposition: disposition,
		AppliedPolicyEventID: fixture.policyEvent,
		State:                protocol.IntakeStateNew, ObservedFrontier: frontier,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: true, ConfigurationResolved: true, DecisionsSettled: true,
		},
		Completeness: completeness,
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(context.Background(), fixture.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceIntakeTriageProjection(context.Background(), record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return coordinate, frontier
}

func TestIntakeWithdrawDryRunSignsOwnCompleteQuarantinedRequest(t *testing.T) {
	fixture := newTeamPolicyCLIFixture(t)
	var requesterKey gonostr.SecretKey
	requesterKey[31] = 99
	requester := requesterKey.Public().Hex()
	t.Setenv("NOSTR_PRIVATE_KEY", requesterKey.Hex())
	coordinate, frontier := seedIntakeWithdrawalSubject(t, fixture, requester, protocol.IntakeDispositionQuarantined, indexstore.CompletenessComplete)

	output, err := runWorkflowCLI("intake", "withdraw", coordinate, "--json", "--dry-run")
	if err != nil {
		t.Fatalf("withdraw err=%v output=%s", err, output)
	}
	var envelope intakeWithdrawEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	if envelope.Schema != intakeWithdrawSchema || !envelope.DryRun || envelope.Event == nil || envelope.Submitter != requester {
		t.Fatalf("envelope=%#v", envelope)
	}
	operation, err := protocol.ValidateOperationEvent(envelope.Event)
	if err != nil {
		t.Fatalf("signed event is invalid: %v", err)
	}
	if operation.Op != protocol.OpTriageWithdraw || operation.Grant != "" || operation.Import != nil {
		t.Fatalf("operation=%#v", operation)
	}
	if !reflect.DeepEqual(operation.Parents, frontier) {
		t.Fatalf("parents=%v want=%v", operation.Parents, frontier)
	}
	if operation.PolicyEventID != fixture.policyEvent || operation.Policy != fixture.policy {
		t.Fatalf("policy pin=%s@%s", operation.Policy, operation.PolicyEventID)
	}
	decision, err := protocol.DecodeIntakeDecision(*operation, int64(envelope.Event.CreatedAt))
	if err != nil {
		t.Fatal(err)
	}
	if decision.Schema != protocol.SchemaIntakeDecisionV2 || decision.Intake != coordinate || decision.IntakeEventID != strings.Repeat("6", 64) ||
		decision.Reason != protocol.IntakeReasonRequesterWithdrawal || decision.Note != "" || decision.PreviousFrontierDigest != protocol.FrontierDigest(frontier) {
		t.Fatalf("decision=%#v", decision)
	}
	if envelope.IntakeEventID != strings.Repeat("6", 64) || envelope.Accepted != 0 || len(envelope.Relays) != 0 {
		t.Fatalf("dry-run publication fields=%#v", envelope)
	}
}

func TestIntakeWithdrawRefusesIncompleteEvidenceBeforeSigning(t *testing.T) {
	fixture := newTeamPolicyCLIFixture(t)
	var requesterKey gonostr.SecretKey
	requesterKey[31] = 98
	requester := requesterKey.Public().Hex()
	t.Setenv("NOSTR_PRIVATE_KEY", requesterKey.Hex())
	coordinate, _ := seedIntakeWithdrawalSubject(t, fixture, requester, protocol.IntakeDispositionQuarantined, indexstore.CompletenessPendingParents)

	output, err := runWorkflowCLI("intake", "withdraw", coordinate, "--json", "--dry-run")
	if commandErrorExitCode(err) != exitIncomplete || !strings.Contains(err.Error(), "evidence is pending_parents") {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if strings.Contains(output, `"event"`) || strings.Contains(output, `"event_id"`) {
		t.Fatalf("incomplete evidence produced a signed event: %s", output)
	}
}

func TestIntakeWithdrawRefusesForeignSignerBeforeIndexRead(t *testing.T) {
	fixture := newTeamPolicyCLIFixture(t)
	var foreign gonostr.SecretKey
	foreign[31] = 99
	t.Setenv("NOSTR_PRIVATE_KEY", foreign.Hex())
	coordinate, err := protocol.IntakeRequestCoordinate(fixture.owner, fixture.repository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist", "index.db")
	output, err := runWorkflowCLI("intake", "withdraw", coordinate, "--json", "--dry-run", "--index-db", missing)
	if err == nil || !strings.Contains(err.Error(), "signer must be the intake submitter") {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if strings.Contains(err.Error(), "open intake index") {
		t.Fatalf("foreign signer reached the index: %v", err)
	}
}

func TestIntakeWithdrawalPublicationOutcomeCountsAcceptanceBeforeError(t *testing.T) {
	partial := errors.New("later relay connection failed")
	envelope := intakeWithdrawEnvelope{}
	err := intakeWithdrawalPublicationOutcome(&envelope, []nip34.RelayPublishResult{
		{Relay: "wss://accepted.example", OK: true},
		{Relay: "wss://failed.example", Error: "offline"},
	}, partial)
	if err != nil || envelope.Accepted != 1 || envelope.Error != partial.Error() {
		t.Fatalf("partial outcome = %#v, %v", envelope, err)
	}

	envelope = intakeWithdrawEnvelope{}
	err = intakeWithdrawalPublicationOutcome(&envelope, []nip34.RelayPublishResult{{Relay: "wss://failed.example", Error: "offline"}}, nil)
	if commandErrorExitCode(err) != exitConflict || envelope.Accepted != 0 {
		t.Fatalf("refused outcome = %#v, %v", envelope, err)
	}

	envelope = intakeWithdrawEnvelope{}
	err = intakeWithdrawalPublicationOutcome(&envelope, nil, context.Canceled)
	if !errors.Is(err, context.Canceled) || envelope.Accepted != 0 {
		t.Fatalf("cancelled outcome = %#v, %v", envelope, err)
	}
}
