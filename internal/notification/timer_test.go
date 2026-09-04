package notification

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type timerEvaluationFixture struct {
	owner, submitter, repository, intake string
	eventID, configurationEventID        string
	policy                               PolicyPin
}

func newTimerEvaluationFixture(t *testing.T) timerEvaluationFixture {
	t.Helper()
	owner, submitter := strings.Repeat("a", 64), strings.Repeat("b", 64)
	repository := "30617:" + owner + ":manifest"
	intake, err := protocol.IntakeRequestCoordinate(submitter, repository, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return timerEvaluationFixture{
		owner: owner, submitter: submitter, repository: repository, intake: intake,
		eventID: strings.Repeat("c", 64), configurationEventID: strings.Repeat("d", 64),
		policy: PolicyPin{Coordinate: "30910:" + owner + ":" + policyD, EventID: strings.Repeat("e", 64)},
	}
}

func (f timerEvaluationFixture) input(t *testing.T, kind protocol.NotificationTimerDeadlineV1, evaluatedAt int64) EvaluationInput {
	t.Helper()
	deadline := int64(200)
	if kind == protocol.NotificationTimerResolution {
		deadline = 300
	}
	source, err := protocol.CanonicalNotificationTimerSourceV1(protocol.NotificationTimerSourceV1{
		Schema: protocol.SchemaNotificationTimerSourceV1, Repository: f.repository, Intake: f.intake,
		IntakeEventID: f.eventID, IntakeCreatedAt: 100, ConfigurationEventID: f.configurationEventID,
		PolicyID: "standard", Deadline: kind, DeadlineAt: deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	visible := Visibility{Readable: true, Complete: true}
	return EvaluationInput{
		Repository: f.repository, Policy: f.policy, EvaluatedAt: evaluatedAt,
		Source: SourceEvent{
			Type:    protocol.NotificationSourceIntakeSLATimer,
			EventID: f.eventID, CreatedAt: 100, Signer: f.submitter, ActorRoot: f.submitter, Authorized: true,
			Timer: &IntakeSLATimerFact{Source: source, SLA: intake.SLAStatus{
				Applies: true, PolicyID: "standard", RespondBy: 200, ResolveBy: 300, Settled: true,
			}},
		},
		Facts: Facts{Complete: true, Recipients: []RecipientFacts{{
			Principal: f.owner, SourceVisibility: visible, CurrentVisibility: visible,
			VisibilityRevision: strings.Repeat("f", 64),
		}}},
	}
}

func TestSLATimerUsesStrictDeadlineAndRealSourceEvent(t *testing.T) {
	f := newTimerEvaluationFixture(t)
	atDeadline, err := Evaluate(f.input(t, protocol.NotificationTimerResponse, 200))
	if err != nil {
		t.Fatal(err)
	}
	if len(atDeadline.Candidates) != 0 {
		t.Fatal("a timer breached at the exact deadline")
	}

	after, err := Evaluate(f.input(t, protocol.NotificationTimerResponse, 201))
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Candidates) != 1 {
		t.Fatalf("candidates=%+v omissions=%+v", after.Candidates, after.Omissions)
	}
	candidate := after.Candidates[0]
	if candidate.Rule != protocol.NotificationRuleIntakeSLAResponseBreach ||
		candidate.SourceEventID != f.eventID || candidate.Evidence.Source.EventID != f.eventID {
		t.Fatalf("timer candidate forged provenance: %+v", candidate)
	}
	if candidate.Evidence.Pins.EvaluatorRevision != protocol.NotificationEvaluatorRevisionV2 {
		t.Fatalf("timer evaluator revision=%s", candidate.Evidence.Pins.EvaluatorRevision)
	}
	delivery, err := candidate.Delivery("worker-1")
	if err != nil {
		t.Fatalf("timer delivery is not canonical: %v", err)
	}
	wrongSource := delivery
	wrongSource.SourceType = protocol.NotificationSourceTask
	wrongSource.DerivationEvidence.Source.Type = protocol.NotificationSourceTask
	if _, err := protocol.CanonicalNotificationDeliveryV1(wrongSource); err == nil {
		t.Fatal("the v2 SLA rule accepted a non-timer source")
	}

	again, err := Evaluate(f.input(t, protocol.NotificationTimerResponse, 201))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, again) {
		t.Fatal("the same timer facts and instant produced a different breach set")
	}
}

func TestSLATimerResponseAndResolutionAreDistinct(t *testing.T) {
	f := newTimerEvaluationFixture(t)
	response, err := Evaluate(f.input(t, protocol.NotificationTimerResponse, 301))
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := Evaluate(f.input(t, protocol.NotificationTimerResolution, 301))
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Candidates) != 1 || len(resolution.Candidates) != 1 {
		t.Fatalf("response=%+v resolution=%+v", response, resolution)
	}
	left, right := response.Candidates[0], resolution.Candidates[0]
	if left.SourceEventID != right.SourceEventID || left.RuleRevision == right.RuleRevision || left.IdempotencyKey == right.IdempotencyKey {
		t.Fatalf("two SLA clocks did not share real provenance and keep distinct identity: left=%+v right=%+v", left, right)
	}
}

func TestSLATimerReusesSettlementAndSatisfactionFacts(t *testing.T) {
	f := newTimerEvaluationFixture(t)
	unsettled := f.input(t, protocol.NotificationTimerResponse, 500)
	unsettled.Source.Timer.SLA.Settled = false
	result, err := Evaluate(unsettled)
	if !errors.Is(err, ErrIncompleteEvidence) || len(result.Candidates) != 0 ||
		!reflect.DeepEqual(result.Evidence.IncompleteReasons, []string{ReasonSLAUnsettled}) {
		t.Fatalf("unsettled result=%+v err=%v", result, err)
	}

	answered := f.input(t, protocol.NotificationTimerResponse, 500)
	answered.Source.Timer.SLA.RespondedAt = 200
	answered.Source.Timer.SLA.RespondedEventID = strings.Repeat("9", 64)
	result, err = Evaluate(answered)
	if err != nil || len(result.Candidates) != 0 {
		t.Fatalf("in-window answer breached: result=%+v err=%v", result, err)
	}

	late := f.input(t, protocol.NotificationTimerResponse, 500)
	late.Source.Timer.SLA.RespondedAt = 201
	late.Source.Timer.SLA.RespondedEventID = strings.Repeat("9", 64)
	result, err = Evaluate(late)
	if err != nil || len(result.Candidates) != 1 {
		t.Fatalf("late answer erased breach: result=%+v err=%v", result, err)
	}
}
