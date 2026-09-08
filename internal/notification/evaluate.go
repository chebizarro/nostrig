package notification

import (
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Evaluate derives every notification one authoritative source event produces.
//
// The precedence is frozen and total:
//
//	source eligibility → complete recipient visibility → self suppression →
//	preferences.enabled → mute → route rule filter → schedule → candidate
//
// It runs in that order because each step is a stronger statement than the one
// after it. A person who muted a task means it regardless of how many routes
// they have; a person who cannot read the source must not be told it exists no
// matter what they asked for.
func Evaluate(input EvaluationInput) (EvaluationResult, error) {
	canonical, err := CanonicalEvaluationInput(input)
	if err != nil {
		return EvaluationResult{}, err
	}
	inputDigest, err := digestJSON(canonical)
	if err != nil {
		return EvaluationResult{}, err
	}
	evaluatorRevision := protocol.NotificationEvaluatorRevisionV1
	if canonical.Source.Type == protocol.NotificationSourceIntakeSLATimer {
		evaluatorRevision = protocol.NotificationEvaluatorRevisionV2
	}
	if canonical.Source.Type == protocol.NotificationSourceCustomerSLATimer {
		evaluatorRevision = protocol.NotificationEvaluatorRevisionV3
	}

	var incomplete []string
	if !canonical.Facts.Complete {
		// A recipient enumeration that might be short is the one failure this
		// package cannot survive: the person who is missing is exactly the
		// person who asked to be told.
		incomplete = append(incomplete, ReasonFactsIncomplete)
		incomplete = append(incomplete, canonical.Facts.Reasons...)
	}
	if !canonical.Source.Authorized {
		incomplete = append(incomplete, ReasonSourceUnauthorized)
	}

	matches, matchReasons := deriveMatches(canonical)
	incomplete = append(incomplete, matchReasons...)

	recipients := make(map[string]RecipientFacts, len(canonical.Facts.Recipients))
	for _, recipient := range canonical.Facts.Recipients {
		recipients[recipient.Principal] = recipient
	}
	digests := make(map[string]string, len(recipients))

	var candidates []Candidate
	var omissions []Omission
	for _, current := range matches {
		if current.unsupportedTarget {
			omissions = append(omissions, omissionFor(current, "", "", OmissionUnsupportedTarget))
			continue
		}
		facts, known := recipients[current.recipient]
		if !known {
			// The rule named somebody the caller did not describe. Guessing at
			// their preferences would be inventing consent.
			incomplete = append(incomplete, ReasonRecipientFactsMissing)
			continue
		}
		if !facts.SourceVisibility.Complete || !facts.CurrentVisibility.Complete {
			incomplete = append(incomplete, ReasonVisibilityIncomplete)
			continue
		}
		if !facts.SourceVisibility.Readable || !facts.CurrentVisibility.Readable {
			// Both instants matter: the first refuses a notification about
			// something they were never allowed to see, the second refuses one
			// to somebody who has since been removed from the scope.
			omissions = append(omissions, omissionFor(current, "", "", OmissionNotVisible))
			continue
		}
		if current.recipient == canonical.Source.ActorRoot {
			omissions = append(omissions, omissionFor(current, "", "", OmissionSelf))
			continue
		}

		preferences := effectivePreferences(facts, canonical)
		if !preferences.Enabled {
			omissions = append(omissions, omissionFor(current, "", "", OmissionPreferencesDisabled))
			continue
		}
		if muted(preferences, current, canonical.Source.ActorRoot) {
			omissions = append(omissions, omissionFor(current, "", "", OmissionMuted))
			continue
		}

		preferenceDigest, ok := digests[current.recipient]
		if !ok {
			digestPreferences := preferences
			if facts.Preferences != nil {
				// Routing may use router-local opened interests, but CAS evidence
				// always commits to the sealed wire payload and its ciphertext.
				digestPreferences = *facts.Preferences
			}
			preferenceDigest, err = protocol.NotificationPreferencesDigest(digestPreferences)
			if err != nil {
				return EvaluationResult{}, fmt.Errorf("recipient %s preferences digest: %w", current.recipient, err)
			}
			digests[current.recipient] = preferenceDigest
		}

		applied := false
		for _, route := range preferences.Routes {
			if !route.AppliesTo(current.rule) {
				continue
			}
			applied = true
			if !route.Enabled {
				omissions = append(omissions, omissionFor(current, route.Channel, route.TargetRef, OmissionRouteDisabled))
				continue
			}
			switch route.Schedule.Mode {
			case protocol.NotificationSchedulePaused:
				omissions = append(omissions, omissionFor(current, route.Channel, route.TargetRef, OmissionSchedulePaused))
				continue
			case protocol.NotificationScheduleImmediate:
			default:
				omissions = append(omissions, omissionFor(current, route.Channel, route.TargetRef, OmissionScheduleNotSupported))
				continue
			}
			candidate, err := buildCandidate(canonical, current, facts, route, preferenceDigest, evaluatorRevision)
			if err != nil {
				return EvaluationResult{}, err
			}
			candidates = append(candidates, candidate)
		}
		if !applied {
			omissions = append(omissions, omissionFor(current, "", "", OmissionNoMatchingRoute))
		}
	}

	if len(candidates) > protocol.MaxNotificationCandidates {
		incomplete = append(incomplete, ReasonCandidateOverflow)
	}

	sortCandidates(candidates)
	sortOmissions(omissions)

	reasons, err := sortedUnique(incomplete)
	if err != nil {
		return EvaluationResult{}, err
	}
	if len(reasons) != 0 {
		// Nothing partial escapes. A caller that received some candidates and a
		// warning would publish them, and the notifications the missing facts
		// would have produced would never be published by anybody.
		result := EvaluationResult{}
		evidence, err := buildEvidence(canonical, result, inputDigest, evaluatorRevision, false, reasons)
		if err != nil {
			return EvaluationResult{}, err
		}
		result.Evidence = evidence
		return result, fmt.Errorf("%w: %v", ErrIncompleteEvidence, reasons)
	}

	result := EvaluationResult{Candidates: candidates, Omissions: omissions}
	evidence, err := buildEvidence(canonical, result, inputDigest, evaluatorRevision, true, nil)
	if err != nil {
		return EvaluationResult{}, err
	}
	result.Evidence = evidence
	return result, nil
}

func buildCandidate(input EvaluationInput, current match, facts RecipientFacts,
	route protocol.NotificationRouteV1, preferenceDigest, evaluatorRevision string) (Candidate, error) {
	if !protocol.NotificationRuleValidForEvaluator(evaluatorRevision, current.rule) {
		return Candidate{}, fmt.Errorf("rule %q does not belong to source evaluator %s", current.rule, evaluatorRevision)
	}
	pins := protocol.NotificationRulePinsV1{
		EvaluatorRevision:     evaluatorRevision,
		Rule:                  current.rule,
		SubjectType:           current.subjectType,
		Subject:               current.subject,
		Team:                  current.team,
		TargetRef:             route.TargetRef,
		ActorRoot:             input.Source.ActorRoot,
		PolicyEventID:         input.Policy.EventID,
		PreferenceEventID:     facts.PreferenceEventID,
		PreferenceDigest:      preferenceDigest,
		ViewCoordinate:        current.view.coordinate,
		ViewEventID:           current.view.eventID,
		ViewIntentEventID:     current.view.intentEventID,
		MembershipDeltaDigest: current.view.deltaDigest,
		Transition:            current.view.transition,
		SLAPolicyEventID:      current.sla.policyEventID,
		CustomerEventID:       current.sla.customerEventID,
		Tier:                  current.sla.tier,
		Threshold:             current.sla.threshold,
	}
	ruleRevision, err := protocol.NotificationRuleRevisionV1(pins)
	if err != nil {
		return Candidate{}, fmt.Errorf("rule revision for %s: %w", current.rule, err)
	}
	key, err := protocol.NotificationIdempotencyKeyV1(current.recipient, input.Source.EventID, ruleRevision, route.Channel)
	if err != nil {
		return Candidate{}, fmt.Errorf("idempotency key for %s: %w", current.rule, err)
	}
	evidence, err := protocol.CanonicalNotificationDerivationEvidenceV1(protocol.NotificationDerivationEvidenceV1{
		Schema:     protocol.SchemaNotificationDerivationV1,
		Repository: input.Repository,
		Source: protocol.NotificationSourcePinV1{
			Type:      input.Source.Type,
			EventID:   input.Source.EventID,
			CreatedAt: input.Source.CreatedAt,
		},
		Pins:               pins,
		VisibilityRevision: facts.VisibilityRevision,
		EvaluatedAt:        input.EvaluatedAt,
		Complete:           true,
	})
	if err != nil {
		return Candidate{}, fmt.Errorf("derivation evidence for %s: %w", current.rule, err)
	}
	return Candidate{
		Recipient:       current.recipient,
		Rule:            current.rule,
		Channel:         route.Channel,
		TargetRef:       route.TargetRef,
		SubjectType:     current.subjectType,
		Subject:         current.subject,
		Team:            current.team,
		SourceType:      input.Source.Type,
		SourceEventID:   input.Source.EventID,
		SourceCreatedAt: input.Source.CreatedAt,
		RuleRevision:    ruleRevision,
		IdempotencyKey:  key,
		Evidence:        evidence,
	}, nil
}

// Delivery renders one candidate as the typed payload a worker publishes. The
// only thing it adds is the identity of the worker accountable for sending it;
// everything else was already decided by the pure evaluation.
func (c Candidate) Delivery(workerIdentity string) (protocol.NotificationDeliveryV1, error) {
	delivery := protocol.NotificationDeliveryV1{
		Schema:             protocol.SchemaNotificationDeliveryV1,
		Repository:         c.Evidence.Repository,
		Recipient:          c.Recipient,
		WorkerIdentity:     workerIdentity,
		SourceType:         c.SourceType,
		SourceEventID:      c.SourceEventID,
		SourceCreatedAt:    c.SourceCreatedAt,
		Rule:               c.Rule,
		RuleRevision:       c.RuleRevision,
		Channel:            c.Channel,
		TargetRef:          c.TargetRef,
		SubjectType:        c.SubjectType,
		Subject:            c.Subject,
		Team:               c.Team,
		IdempotencyKey:     c.IdempotencyKey,
		DerivationEvidence: c.Evidence,
	}
	return protocol.CanonicalNotificationDeliveryV1(delivery)
}

func buildEvidence(input EvaluationInput, result EvaluationResult, inputDigest, evaluatorRevision string,
	complete bool, reasons []string) (EvaluationEvidence, error) {
	resultDigest, err := digestJSON(struct {
		Candidates []Candidate `json:"candidates"`
		Omissions  []Omission  `json:"omissions"`
	}{Candidates: result.Candidates, Omissions: result.Omissions})
	if err != nil {
		return EvaluationEvidence{}, err
	}
	return EvaluationEvidence{
		Schema:     SchemaEvaluationEvidenceV1,
		Repository: input.Repository,
		Source: protocol.NotificationSourcePinV1{
			Type:      input.Source.Type,
			EventID:   input.Source.EventID,
			CreatedAt: input.Source.CreatedAt,
		},
		EvaluatorRevision: evaluatorRevision,
		EvaluatedAt:       input.EvaluatedAt,
		RecipientCount:    len(input.Facts.Recipients),
		CandidateCount:    len(result.Candidates),
		OmissionCount:     len(result.Omissions),
		Complete:          complete,
		IncompleteReasons: reasons,
		InputDigest:       inputDigest,
		ResultDigest:      resultDigest,
	}, nil
}

func muted(preferences protocol.NotificationPreferencesV1, current match, actorRoot string) bool {
	for _, mute := range preferences.Mutes {
		if mute.MuteMatches(current.rule, current.muteTask, current.muteProject, current.muteView, current.team, actorRoot) {
			return true
		}
	}
	return false
}

func omissionFor(current match, channel protocol.NotificationChannelV1, targetRef, reason string) Omission {
	return Omission{
		Recipient: current.recipient,
		Rule:      current.rule,
		Subject:   current.subject,
		Channel:   channel,
		TargetRef: targetRef,
		Reason:    reason,
	}
}

func sortCandidates(candidates []Candidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		for _, pair := range [][2]string{
			{left.Recipient, right.Recipient},
			{left.SourceEventID, right.SourceEventID},
			{left.RuleRevision, right.RuleRevision},
			{string(left.Channel), string(right.Channel)},
			{left.TargetRef, right.TargetRef},
			{left.Subject, right.Subject},
		} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
}

func sortOmissions(omissions []Omission) {
	sort.SliceStable(omissions, func(i, j int) bool {
		left, right := omissions[i], omissions[j]
		for _, pair := range [][2]string{
			{left.Recipient, right.Recipient},
			{string(left.Rule), string(right.Rule)},
			{left.Subject, right.Subject},
			{string(left.Channel), string(right.Channel)},
			{left.TargetRef, right.TargetRef},
			{left.Reason, right.Reason},
		} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
}
