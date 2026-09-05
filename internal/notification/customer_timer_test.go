package notification

import (
	"errors"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type customerTimerFixture struct {
	timerEvaluationFixture
	customer string
}

func newCustomerTimerFixture(t *testing.T) customerTimerFixture {
	t.Helper()
	base := newTimerEvaluationFixture(t)
	owner := strings.Repeat("a", 64)
	customer, err := protocol.CustomerCoordinate(owner, base.repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	return customerTimerFixture{timerEvaluationFixture: base, customer: customer}
}

// input builds a customer-tier breach or approaching question. The breach
// deadline is 1100 and the approaching mark is 900 (80% of a 1000-second
// response window starting at the intake instant 100).
func (f customerTimerFixture) input(t *testing.T, threshold protocol.NotificationTimerThresholdV1, evaluatedAt int64, fact CustomerSLATimerFact) EvaluationInput {
	t.Helper()
	deadlineAt, err := protocol.CustomerSLATimerDeadlineAt(100, 1000, threshold)
	if err != nil {
		t.Fatal(err)
	}
	source, err := protocol.CanonicalNotificationTimerSourceV1(protocol.NotificationTimerSourceV1{
		Schema: protocol.SchemaNotificationTimerSourceV2, Repository: f.repository, Intake: f.intake,
		IntakeEventID: f.eventID, IntakeCreatedAt: 100,
		SLAPolicyEventID: strings.Repeat("2", 64), Customer: f.customer,
		CustomerEventID: strings.Repeat("3", 64), Tier: "strategic",
		Deadline: protocol.NotificationTimerResponse, Threshold: threshold, DeadlineAt: deadlineAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	fact.Source = source
	visible := Visibility{Readable: true, Complete: true}
	return EvaluationInput{
		Repository: f.repository, Policy: f.policy, EvaluatedAt: evaluatedAt,
		Source: SourceEvent{
			Type:    protocol.NotificationSourceCustomerSLATimer,
			EventID: f.eventID, CreatedAt: 100, Signer: f.submitter, ActorRoot: f.submitter, Authorized: true,
			CustomerTimer: &fact,
		},
		Facts: Facts{Complete: true, Recipients: []RecipientFacts{{
			Principal: f.owner, SourceVisibility: visible, CurrentVisibility: visible,
			VisibilityRevision: strings.Repeat("f", 64),
		}}},
	}
}

func TestCustomerSLABreachRuleIsStrictAndLateAnswerStillBreaches(t *testing.T) {
	f := newCustomerTimerFixture(t)
	settled := CustomerSLATimerFact{Settled: true}

	atDeadline, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdBreach, 1100, settled))
	if err != nil || len(atDeadline.Candidates) != 0 {
		t.Fatalf("at deadline = %+v err=%v", atDeadline.Candidates, err)
	}
	after, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdBreach, 1101, settled))
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Candidates) != 1 || after.Candidates[0].Rule != protocol.NotificationRuleCustomerSLAResponseBreach ||
		after.Candidates[0].SourceEventID != f.eventID || after.Candidates[0].Recipient != f.owner {
		t.Fatalf("breach candidates = %+v", after.Candidates)
	}
	pins := after.Candidates[0].Evidence.Pins
	if pins.EvaluatorRevision != protocol.NotificationEvaluatorRevisionV3 || pins.Tier != "strategic" ||
		pins.Threshold != protocol.NotificationTimerThresholdBreach ||
		pins.SLAPolicyEventID != strings.Repeat("2", 64) || pins.CustomerEventID != strings.Repeat("3", 64) {
		t.Fatalf("breach pins = %+v", pins)
	}

	late := settled
	late.RespondedAt, late.RespondedEventID = 1200, strings.Repeat("4", 64)
	lateResult, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdBreach, 1301, late))
	if err != nil || len(lateResult.Candidates) != 1 {
		t.Fatalf("late answer erased the breach: %+v err=%v", lateResult.Candidates, err)
	}
	inTime := settled
	inTime.RespondedAt, inTime.RespondedEventID = 1050, strings.Repeat("4", 64)
	answered, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdBreach, 1301, inTime))
	if err != nil || len(answered.Candidates) != 0 {
		t.Fatalf("an in-time answer still breached: %+v err=%v", answered.Candidates, err)
	}
}

func TestCustomerSLAApproachingRuleFiresOnlyWhileUnanswered(t *testing.T) {
	f := newCustomerTimerFixture(t)
	settled := CustomerSLATimerFact{Settled: true}

	result, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdApproaching, 901, settled))
	if err != nil || len(result.Candidates) != 1 ||
		result.Candidates[0].Rule != protocol.NotificationRuleCustomerSLAResponseApproaching {
		t.Fatalf("approaching candidates = %+v err=%v", result.Candidates, err)
	}
	answered := settled
	answered.RespondedAt, answered.RespondedEventID = 850, strings.Repeat("4", 64)
	quiet, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdApproaching, 901, answered))
	if err != nil || len(quiet.Candidates) != 0 {
		t.Fatalf("an answered clock still approached: %+v err=%v", quiet.Candidates, err)
	}
}

func TestCustomerSLAUnsettledStreamRefusesToAccuse(t *testing.T) {
	f := newCustomerTimerFixture(t)
	_, err := Evaluate(f.input(t, protocol.NotificationTimerThresholdBreach, 1101, CustomerSLATimerFact{}))
	if !errors.Is(err, ErrIncompleteEvidence) {
		t.Fatalf("unsettled evaluation err = %v", err)
	}
}
