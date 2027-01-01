package notificationworker

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// customerSLATimerSources derives every current customer-tier deadline from
// one consistent read: the admitted requests, their linked unarchived
// customers, and the single current sla-policy revision. It is a pure function
// of indexed signed state; no clock participates.
func customerSLATimerSources(repository string, policy indexstore.SLAPolicyRecord, policyFound bool,
	records []indexstore.IntakeTriageRecord, linked map[string][]indexstore.CustomerRecord) ([]protocol.NotificationTimerSourceV1, error) {
	if !policyFound || policy.Completeness != indexstore.CompletenessComplete || len(policy.SLAPolicy.Tiers) == 0 {
		return nil, nil
	}
	out := []protocol.NotificationTimerSourceV1{}
	for _, record := range records {
		if !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted {
			continue
		}
		for _, customer := range linked[record.Coordinate] {
			if customer.Customer.Archived() {
				continue
			}
			target, ok := protocol.SLAPolicyTierTarget(policy.SLAPolicy, customer.Customer.Tier)
			if !ok {
				continue
			}
			for _, clock := range []struct {
				deadline protocol.NotificationTimerDeadlineV1
				seconds  int64
			}{
				{protocol.NotificationTimerResponse, target.ResponseSeconds},
				{protocol.NotificationTimerResolution, target.ResolutionSeconds},
			} {
				for _, threshold := range []protocol.NotificationTimerThresholdV1{
					protocol.NotificationTimerThresholdApproaching, protocol.NotificationTimerThresholdBreach,
				} {
					deadlineAt, err := protocol.CustomerSLATimerDeadlineAt(record.SubmittedAt, clock.seconds, threshold)
					if err != nil {
						return nil, fmt.Errorf("customer sla timer %s %s: %w", record.Coordinate, clock.deadline, err)
					}
					source, err := protocol.CanonicalNotificationTimerSourceV1(protocol.NotificationTimerSourceV1{
						Schema: protocol.SchemaNotificationTimerSourceV2, Repository: repository,
						Intake: record.Coordinate, IntakeEventID: record.CurrentEventID,
						IntakeCreatedAt:  record.SubmittedAt,
						SLAPolicyEventID: policy.EventID, Customer: customer.Coordinate,
						CustomerEventID: customer.EventID, Tier: customer.Customer.Tier,
						Deadline: clock.deadline, Threshold: threshold, DeadlineAt: deadlineAt,
					})
					if err != nil {
						return nil, fmt.Errorf("customer sla timer %s %s %s: %w", record.Coordinate, clock.deadline, threshold, err)
					}
					out = append(out, source)
				}
			}
		}
	}
	return out, nil
}

// customerSLASatisfaction derives the satisfaction instants of one request's
// clocks from its applied triage decisions, mirroring n75's frozen rule: the
// same qualifying operation sets, measured against the revision whose clock is
// running, earliest (created_at, event_id) wins. Withdrawal satisfies both.
func customerSLASatisfaction(record indexstore.IntakeTriageRecord, decisions []indexstore.IntakeDecisionRecord) notification.CustomerSLATimerFact {
	applied := make(map[string]struct{}, len(record.AppliedEventIDs))
	for _, id := range record.AppliedEventIDs {
		applied[id] = struct{}{}
	}
	fact := notification.CustomerSLATimerFact{Settled: record.SLA.Settled}
	fact.RespondedAt, fact.RespondedEventID = earliestQualifyingDecision(decisions, applied, protocol.IntakeSLAResponseOperations(), record.SubmittedAt)
	fact.ResolvedAt, fact.ResolvedEventID = earliestQualifyingDecision(decisions, applied, protocol.IntakeSLAResolutionOperations(), record.SubmittedAt)
	return fact
}

func earliestQualifyingDecision(decisions []indexstore.IntakeDecisionRecord, applied map[string]struct{}, operations []protocol.OperationName, notBefore int64) (int64, string) {
	qualifying := map[protocol.OperationName]struct{}{}
	for _, op := range operations {
		qualifying[op] = struct{}{}
	}
	var bestAt int64
	bestEvent := ""
	for _, decision := range decisions {
		if _, ok := applied[decision.EventID]; !ok {
			continue
		}
		if _, ok := qualifying[decision.Op]; !ok {
			continue
		}
		if decision.CreatedAt < notBefore {
			continue
		}
		if bestEvent == "" || decision.CreatedAt < bestAt ||
			(decision.CreatedAt == bestAt && decision.EventID < bestEvent) {
			bestAt, bestEvent = decision.CreatedAt, decision.EventID
		}
	}
	return bestAt, bestEvent
}

// buildCustomerSLATimerEvaluationInput rechecks that a scheduled V2 timer
// still names the current admitted request, the current sla-policy revision,
// and the current customer revision with an unchanged tier and intake link.
// found=false means reconciliation made the timer stale and it must cancel.
func (r IndexFactRepository) buildCustomerSLATimerEvaluationInput(ctx context.Context, request TimerFactRequest, source protocol.NotificationTimerSourceV1) (notification.EvaluationInput, bool, error) {
	key, err := indexstore.IntakeRequestKeyForCoordinate(source.Intake)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	customerKey, err := indexstore.CustomerKeyForCoordinate(source.Customer)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}

	var record indexstore.IntakeTriageRecord
	var policy indexstore.SLAPolicyRecord
	var customer indexstore.CustomerRecord
	var found, policyFound, customerFound bool
	var decisions []indexstore.IntakeDecisionRecord
	var preferences []indexstore.NotificationPreferencesRecord
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		record, found, err = tx.IntakeTriage(ctx, key, request.Generation)
		if err != nil || !found {
			return err
		}
		policy, policyFound, err = tx.SLAPolicy(ctx, request.Repository, request.Generation)
		if err != nil {
			return err
		}
		customer, customerFound, err = tx.Customer(ctx, customerKey, request.Generation)
		if err != nil {
			return err
		}
		decisions, err = tx.ListIntakeDecisions(ctx, request.Generation, indexstore.IntakeDecisionQuery{Repository: request.Repository, Intake: source.Intake})
		if err != nil {
			return err
		}
		preferences, err = tx.ListNotificationPreferences(ctx, request.Generation, indexstore.NotificationPreferencesQuery{Repository: request.Repository})
		return err
	}); err != nil {
		return notification.EvaluationInput{}, false, err
	}
	if !found || !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted ||
		record.CurrentEventID != source.IntakeEventID || record.Coordinate != source.Intake ||
		record.SubmittedAt != source.IntakeCreatedAt {
		return notification.EvaluationInput{}, false, nil
	}
	if !policyFound || policy.Completeness != indexstore.CompletenessComplete || policy.EventID != source.SLAPolicyEventID {
		return notification.EvaluationInput{}, false, nil
	}
	if !customerFound || customer.EventID != source.CustomerEventID || customer.Customer.Archived() || customer.Customer.Tier != source.Tier {
		return notification.EvaluationInput{}, false, nil
	}
	linked := false
	for _, link := range customer.Customer.RequestLinks {
		if link.Kind == protocol.CustomerRequestIntake && link.Ref == source.Intake {
			linked = true
			break
		}
	}
	if !linked {
		return notification.EvaluationInput{}, false, nil
	}
	target, ok := protocol.SLAPolicyTierTarget(policy.SLAPolicy, source.Tier)
	if !ok {
		return notification.EvaluationInput{}, false, nil
	}
	seconds := target.ResponseSeconds
	if source.Deadline == protocol.NotificationTimerResolution {
		seconds = target.ResolutionSeconds
	}
	deadlineAt, err := protocol.CustomerSLATimerDeadlineAt(source.IntakeCreatedAt, seconds, source.Threshold)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	if deadlineAt != source.DeadlineAt {
		return notification.EvaluationInput{}, false, fmt.Errorf("current customer SLA deadline for timer %s changed from %d to %d", source.TimerID, source.DeadlineAt, deadlineAt)
	}

	fact := customerSLASatisfaction(record, decisions)
	fact.Source = source

	submitter, _, _, _ := protocol.ParseIntakeRequestCoordinate(source.Intake)
	actorRoot, err := r.Roots.ResolveRoot(ctx, request.Repository, submitter, request.Generation)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	owner, err := protocol.RepositoryCoordinateOwner(request.Repository)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	visibility, err := r.Authority.ResolveRecipientRead(ctx, ReadAuthorityRequest{
		Repository: request.Repository, Principal: owner,
		SourceCreatedAt: source.IntakeCreatedAt, Now: request.EvaluatedAt,
	})
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	recipient := notification.RecipientFacts{
		Principal: owner, SourceVisibility: visibility.AtSource, CurrentVisibility: visibility.Current,
		VisibilityRevision: visibility.Revision,
	}
	for index := range preferences {
		if preferences[index].Key.Owner == owner {
			payload := preferences[index].Clone().Preferences
			recipient.Preferences, recipient.OpenedPreferences, err = r.notificationPreferenceFacts(payload, request.EvaluatedAt)
			if err != nil {
				return notification.EvaluationInput{}, false, fmt.Errorf("open notification preferences for %s: %w", owner, err)
			}
			recipient.PreferenceEventID = preferences[index].EventID
			break
		}
	}

	input := notification.EvaluationInput{
		Repository: request.Repository, Policy: request.Policy, EvaluatedAt: request.EvaluatedAt,
		Source: notification.SourceEvent{
			Type:    protocol.NotificationSourceCustomerSLATimer,
			EventID: source.IntakeEventID, CreatedAt: source.IntakeCreatedAt,
			Signer: submitter, ActorRoot: actorRoot, Authorized: true,
			CustomerTimer: &fact,
		},
		Facts: notification.Facts{Complete: true, Recipients: []notification.RecipientFacts{recipient}},
	}
	canonical, err := notification.CanonicalEvaluationInput(input)
	return canonical, err == nil, err
}
