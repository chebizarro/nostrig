package notificationworker

import (
	"context"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultMaxTimerIntakes is a fail-closed bound on one reconciliation snapshot.
// The extra row is always requested so reaching the bound is distinguishable
// from silently truncating deadlines.
const DefaultMaxTimerIntakes = 10_000

// TimerFactRepository reads n75 intake projections and turns one current SLA
// standing into the same pure notification question a relay-direct client can
// assemble.
type TimerFactRepository interface {
	SnapshotSLATimers(ctx context.Context, repository, generation string, maxIntakes int) ([]protocol.NotificationTimerSourceV1, error)
	BuildSLATimerEvaluationInput(ctx context.Context, request TimerFactRequest) (notification.EvaluationInput, bool, error)
}

// TimerFactRequest names one durable timer at one explicit evaluation instant.
type TimerFactRequest struct {
	Repository  string
	Generation  string
	Source      protocol.NotificationTimerSourceV1
	Policy      notification.PolicyPin
	EvaluatedAt int64
}

// SnapshotSLATimers enumerates the response and resolution deadlines of every
// current admitted request. The snapshot uses one named projection generation;
// no clock participates, and the result order is deterministic.
func (r IndexFactRepository) SnapshotSLATimers(ctx context.Context, repository, generation string, maxIntakes int) ([]protocol.NotificationTimerSourceV1, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("notification timer facts have no index")
	}
	if maxIntakes <= 0 {
		maxIntakes = DefaultMaxTimerIntakes
	}
	var records []indexstore.IntakeTriageRecord
	revisions := map[string]indexstore.IntakeRequestRecord{}
	var slaPolicy indexstore.SLAPolicyRecord
	var slaPolicyFound bool
	linked := map[string][]indexstore.CustomerRecord{}
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		records, err = tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll, Limit: maxIntakes + 1,
		})
		if err != nil {
			return err
		}
		if len(records) > maxIntakes {
			return fmt.Errorf("notification timer snapshot exceeds %d intake records", maxIntakes)
		}
		for _, record := range records {
			if !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted || !record.SLA.Applies {
				continue
			}
			revision, found, err := tx.IntakeRequestRevision(ctx, repository, generation, record.CurrentEventID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("intake timer %s cannot resolve current retained revision %s", record.Coordinate, record.CurrentEventID)
			}
			revisions[record.CurrentEventID] = revision
		}
		if slaPolicy, slaPolicyFound, err = tx.SLAPolicy(ctx, repository, generation); err != nil {
			return err
		}
		if slaPolicyFound && slaPolicy.Completeness == indexstore.CompletenessComplete && len(slaPolicy.SLAPolicy.Tiers) != 0 {
			for _, record := range records {
				if !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted {
					continue
				}
				customers, err := tx.ListCustomers(ctx, generation, indexstore.CustomerQuery{
					Repository: repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: record.Coordinate,
				})
				if err != nil {
					return err
				}
				if len(customers) != 0 {
					linked[record.Coordinate] = customers
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	out := make([]protocol.NotificationTimerSourceV1, 0, len(records)*2)
	for _, record := range records {
		if !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted || !record.SLA.Applies {
			continue
		}
		revision, found := revisions[record.CurrentEventID]
		if !found || revision.EventID != record.CurrentEventID || revision.Coordinate != record.Coordinate ||
			revision.Author != record.Submitter || revision.CreatedAt != record.SubmittedAt {
			return nil, fmt.Errorf("intake timer %s cannot resolve current retained revision %s", record.Coordinate, record.CurrentEventID)
		}
		for _, deadline := range []struct {
			kind protocol.NotificationTimerDeadlineV1
			at   int64
		}{
			{protocol.NotificationTimerResponse, record.SLA.RespondBy},
			{protocol.NotificationTimerResolution, record.SLA.ResolveBy},
		} {
			source, err := protocol.CanonicalNotificationTimerSourceV1(protocol.NotificationTimerSourceV1{
				Schema: protocol.SchemaNotificationTimerSourceV1, Repository: repository,
				Intake: record.Coordinate, IntakeEventID: record.CurrentEventID,
				IntakeCreatedAt: record.SubmittedAt, ConfigurationEventID: revision.Request.ConfigurationEventID,
				PolicyID: record.SLA.PolicyID, Deadline: deadline.kind, DeadlineAt: deadline.at,
			})
			if err != nil {
				return nil, fmt.Errorf("intake timer %s %s: %w", record.Coordinate, deadline.kind, err)
			}
			out = append(out, source)
		}
	}
	customerSources, err := customerSLATimerSources(repository, slaPolicy, slaPolicyFound, records, linked)
	if err != nil {
		return nil, err
	}
	out = append(out, customerSources...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].DeadlineAt != out[j].DeadlineAt {
			return out[i].DeadlineAt < out[j].DeadlineAt
		}
		return out[i].TimerID < out[j].TimerID
	})
	return out, nil
}

// BuildSLATimerEvaluationInput rechecks that a scheduled timer still names the
// current admitted request, then copies satisfaction and settlement directly
// from n75's SLAStatus. found=false means reconciliation made the timer stale.
func (r IndexFactRepository) BuildSLATimerEvaluationInput(ctx context.Context, request TimerFactRequest) (notification.EvaluationInput, bool, error) {
	if r.Store == nil || r.Authority == nil || r.Roots == nil {
		return notification.EvaluationInput{}, false, fmt.Errorf("notification timer fact repository is not configured")
	}
	source, err := protocol.CanonicalNotificationTimerSourceV1(request.Source)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}
	if source.Schema == protocol.SchemaNotificationTimerSourceV2 {
		return r.buildCustomerSLATimerEvaluationInput(ctx, request, source)
	}
	key, err := indexstore.IntakeRequestKeyForCoordinate(source.Intake)
	if err != nil {
		return notification.EvaluationInput{}, false, err
	}

	var record indexstore.IntakeTriageRecord
	var revision indexstore.IntakeRequestRecord
	var found, revisionFound bool
	var preferences []indexstore.NotificationPreferencesRecord
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		record, found, err = tx.IntakeTriage(ctx, key, request.Generation)
		if err != nil || !found {
			return err
		}
		revision, revisionFound, err = tx.IntakeRequestRevision(ctx, request.Repository, request.Generation, source.IntakeEventID)
		if err != nil {
			return err
		}
		preferences, err = tx.ListNotificationPreferences(ctx, request.Generation, indexstore.NotificationPreferencesQuery{Repository: request.Repository})
		return err
	}); err != nil {
		return notification.EvaluationInput{}, false, err
	}
	if !found || !revisionFound || !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted ||
		record.CurrentEventID != source.IntakeEventID || record.Coordinate != source.Intake ||
		record.SubmittedAt != source.IntakeCreatedAt || record.SLA.PolicyID != source.PolicyID ||
		revision.Request.ConfigurationEventID != source.ConfigurationEventID {
		return notification.EvaluationInput{}, false, nil
	}
	deadlineAt := record.SLA.RespondBy
	if source.Deadline == protocol.NotificationTimerResolution {
		deadlineAt = record.SLA.ResolveBy
	}
	if deadlineAt != source.DeadlineAt {
		return notification.EvaluationInput{}, false, fmt.Errorf("current SLA deadline for timer %s changed from %d to %d", source.TimerID, source.DeadlineAt, deadlineAt)
	}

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
			Type:    protocol.NotificationSourceIntakeSLATimer,
			EventID: source.IntakeEventID, CreatedAt: source.IntakeCreatedAt,
			Signer: submitter, ActorRoot: actorRoot, Authorized: true,
			Timer: &notification.IntakeSLATimerFact{Source: source, SLA: record.SLA},
		},
		Facts: notification.Facts{Complete: true, Recipients: []notification.RecipientFacts{recipient}},
	}
	canonical, err := notification.CanonicalEvaluationInput(input)
	return canonical, err == nil, err
}
