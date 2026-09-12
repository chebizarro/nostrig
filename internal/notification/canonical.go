package notification

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
)

// CanonicalEvaluationInput validates a derivation question and returns its
// canonical form: recipients sorted by principal, view transitions in one
// deterministic order, every preference document through the protocol
// canonicalizer.
//
// Canonicalizing rather than demanding canonical input follows the saved-view
// rule for facts: a caller assembles these from whatever order a store returned
// them in, and what has to hold is that two callers holding the same facts in
// different orders derive the same notifications and the same keys.
func CanonicalEvaluationInput(input EvaluationInput) (EvaluationInput, error) {
	canonical := input
	if err := protocol.ValidateRepositoryCoordinate(canonical.Repository); err != nil {
		return EvaluationInput{}, fmt.Errorf("repository: %w", err)
	}
	if err := protocol.ValidatePolicyCoordinate(canonical.Policy.Coordinate, canonical.Repository); err != nil {
		return EvaluationInput{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexDigest(canonical.Policy.EventID) {
		return EvaluationInput{}, fmt.Errorf("policy.event_id must be a lowercase event ID")
	}
	if canonical.EvaluatedAt <= 0 {
		return EvaluationInput{}, fmt.Errorf("evaluated_at must be a positive Unix second")
	}

	source, err := canonicalSourceEvent(canonical.Source, canonical.Repository)
	if err != nil {
		return EvaluationInput{}, err
	}
	if canonical.EvaluatedAt < source.CreatedAt {
		return EvaluationInput{}, fmt.Errorf("evaluated_at precedes the source event")
	}
	canonical.Source = source

	facts, err := canonicalFacts(canonical.Facts, canonical.Repository)
	if err != nil {
		return EvaluationInput{}, err
	}
	canonical.Facts = facts
	return canonical, nil
}

// EvaluationInputDigest is the stable identity of one canonical question. Two
// runs sharing this digest must produce identical candidates, which is what
// makes a client-derived inbox checkable against a worker's.
func EvaluationInputDigest(input EvaluationInput) (string, error) {
	canonical, err := CanonicalEvaluationInput(input)
	if err != nil {
		return "", err
	}
	return digestJSON(canonical)
}

func canonicalSourceEvent(input SourceEvent, repository string) (SourceEvent, error) {
	source := input
	if !source.Type.Valid() {
		return SourceEvent{}, fmt.Errorf("source.type %q is unknown", source.Type)
	}
	if !lowerHexDigest(source.EventID) {
		return SourceEvent{}, fmt.Errorf("source.event_id must be a lowercase event ID")
	}
	if source.CreatedAt <= 0 {
		return SourceEvent{}, fmt.Errorf("source.created_at must be positive")
	}
	if !lowerHexDigest(source.Signer) || !lowerHexDigest(source.ActorRoot) {
		return SourceEvent{}, fmt.Errorf("source.signer and source.actor_root must be lowercase public keys")
	}
	if source.Team != "" {
		if _, _, err := protocol.ParseTeamCoordinate(source.Team); err != nil {
			return SourceEvent{}, fmt.Errorf("source.team: %w", err)
		}
		anchor, err := protocol.TeamAnchorRepository(source.Team)
		if err != nil {
			return SourceEvent{}, fmt.Errorf("source.team: %w", err)
		}
		if anchor != repository {
			return SourceEvent{}, fmt.Errorf("source.team is not anchored in repository %s", repository)
		}
	}

	// Exactly one typed body, and it must be the one its source type names. A
	// source carrying two bodies would let one event derive two unrelated
	// notifications from facts nobody cross-checked.
	present := 0
	for _, set := range []bool{source.Task != nil, source.Comment != nil, source.ProjectHealth != nil, source.Grant != nil, source.Timer != nil, source.CustomerTimer != nil} {
		if set {
			present++
		}
	}
	if present != 1 {
		return SourceEvent{}, fmt.Errorf("source must carry exactly one typed body, found %d", present)
	}
	switch source.Type {
	case protocol.NotificationSourceTask:
		if source.Task == nil {
			return SourceEvent{}, fmt.Errorf("a task-operation source must carry task facts")
		}
		if !validTaskIdentifier(source.Task.TaskID) {
			return SourceEvent{}, fmt.Errorf("source.task.task_id must be a canonical task identifier")
		}
		for name, value := range map[string]string{
			"assignee_before": source.Task.AssigneeBefore, "assignee_after": source.Task.AssigneeAfter,
		} {
			if value != "" && !lowerHexDigest(value) {
				return SourceEvent{}, fmt.Errorf("source.task.%s must be a lowercase root principal", name)
			}
		}
	case protocol.NotificationSourceComment:
		if source.Comment == nil {
			return SourceEvent{}, fmt.Errorf("a comment-operation source must carry comment facts")
		}
		if !validTaskIdentifier(source.Comment.TaskID) {
			return SourceEvent{}, fmt.Errorf("source.comment.task_id must be a canonical task identifier")
		}
		if !source.Comment.Action.Valid() || !source.Comment.Mode.Valid() {
			return SourceEvent{}, fmt.Errorf("source.comment action and mode must be known")
		}
	case protocol.NotificationSourceProjectHealth:
		if source.ProjectHealth == nil {
			return SourceEvent{}, fmt.Errorf("a project-health-operation source must carry project health facts")
		}
		anchor, err := protocol.ProjectCoordinateRepository(source.ProjectHealth.Project)
		if err != nil {
			return SourceEvent{}, fmt.Errorf("source.project_health.project: %w", err)
		}
		if anchor != repository {
			return SourceEvent{}, fmt.Errorf("source.project_health.project is not anchored in repository %s", repository)
		}
		if !lowerHexDigest(source.ProjectHealth.ProjectEventID) {
			return SourceEvent{}, fmt.Errorf("source.project_health.project_event_id must be a lowercase event ID")
		}
	case protocol.NotificationSourceSecurity:
		if source.Grant == nil {
			return SourceEvent{}, fmt.Errorf("a security-operation source must carry grant facts")
		}
		if !lowerHexDigest(source.Grant.GrantID) {
			return SourceEvent{}, fmt.Errorf("source.grant.grant_id must be a lowercase event ID")
		}
		if !lowerHexDigest(source.Grant.Principal) {
			return SourceEvent{}, fmt.Errorf("source.grant.principal must be a lowercase root principal")
		}
		if _, _, err := protocol.ParseTeamCoordinate(source.Grant.Team); err != nil {
			return SourceEvent{}, fmt.Errorf("source.grant.team: %w", err)
		}
	case protocol.NotificationSourceIntakeSLATimer:
		if source.Timer == nil {
			return SourceEvent{}, fmt.Errorf("an intake-sla-timer source must carry timer facts")
		}
		if source.Team != "" {
			return SourceEvent{}, fmt.Errorf("an intake-sla-timer source is repository scoped and forbids a team")
		}
		timer, err := protocol.CanonicalNotificationTimerSourceV1(source.Timer.Source)
		if err != nil {
			return SourceEvent{}, fmt.Errorf("source.timer: %w", err)
		}
		if timer.Schema != protocol.SchemaNotificationTimerSourceV1 {
			return SourceEvent{}, fmt.Errorf("an intake-sla-timer source requires a v1 timer identity")
		}
		submitter, _, _, _ := protocol.ParseIntakeRequestCoordinate(timer.Intake)
		if timer.Repository != repository || timer.IntakeEventID != source.EventID ||
			timer.IntakeCreatedAt != source.CreatedAt || submitter != source.Signer {
			return SourceEvent{}, fmt.Errorf("source.timer does not identify this retained intake event")
		}
		sla := source.Timer.SLA
		if !sla.Applies || sla.PolicyID != timer.PolicyID {
			return SourceEvent{}, fmt.Errorf("source.timer SLA does not apply under the pinned policy")
		}
		expectedDeadline := sla.RespondBy
		if timer.Deadline == protocol.NotificationTimerResolution {
			expectedDeadline = sla.ResolveBy
		}
		if expectedDeadline != timer.DeadlineAt {
			return SourceEvent{}, fmt.Errorf("source.timer deadline does not match the authoritative SLA standing")
		}
		for _, satisfaction := range []struct {
			name    string
			at      int64
			eventID string
		}{
			{"response", sla.RespondedAt, sla.RespondedEventID},
			{"resolution", sla.ResolvedAt, sla.ResolvedEventID},
		} {
			if satisfaction.at == 0 {
				if satisfaction.eventID != "" {
					return SourceEvent{}, fmt.Errorf("source.timer %s event requires its satisfaction instant", satisfaction.name)
				}
				continue
			}
			if satisfaction.at < source.CreatedAt || !lowerHexDigest(satisfaction.eventID) {
				return SourceEvent{}, fmt.Errorf("source.timer %s satisfaction must name a real event at or after the intake instant", satisfaction.name)
			}
		}
		source.Timer.Source = timer
	case protocol.NotificationSourceCustomerSLATimer:
		if source.CustomerTimer == nil {
			return SourceEvent{}, fmt.Errorf("a customer-sla-timer source must carry customer timer facts")
		}
		if source.Team != "" {
			return SourceEvent{}, fmt.Errorf("a customer-sla-timer source is repository scoped and forbids a team")
		}
		timer, err := protocol.CanonicalNotificationTimerSourceV1(source.CustomerTimer.Source)
		if err != nil {
			return SourceEvent{}, fmt.Errorf("source.customer_timer: %w", err)
		}
		if timer.Schema != protocol.SchemaNotificationTimerSourceV2 {
			return SourceEvent{}, fmt.Errorf("a customer-sla-timer source requires a v2 timer identity")
		}
		submitter, _, _, _ := protocol.ParseIntakeRequestCoordinate(timer.Intake)
		if timer.Repository != repository || timer.IntakeEventID != source.EventID ||
			timer.IntakeCreatedAt != source.CreatedAt || submitter != source.Signer {
			return SourceEvent{}, fmt.Errorf("source.customer_timer does not identify this retained intake event")
		}
		for _, satisfaction := range []struct {
			name    string
			at      int64
			eventID string
		}{
			{"response", source.CustomerTimer.RespondedAt, source.CustomerTimer.RespondedEventID},
			{"resolution", source.CustomerTimer.ResolvedAt, source.CustomerTimer.ResolvedEventID},
		} {
			if satisfaction.at == 0 {
				if satisfaction.eventID != "" {
					return SourceEvent{}, fmt.Errorf("source.customer_timer %s event requires its satisfaction instant", satisfaction.name)
				}
				continue
			}
			if satisfaction.at < source.CreatedAt || !lowerHexDigest(satisfaction.eventID) {
				return SourceEvent{}, fmt.Errorf("source.customer_timer %s satisfaction must name a real event at or after the intake instant", satisfaction.name)
			}
		}
		source.CustomerTimer.Source = timer
	}
	return source, nil
}

func canonicalFacts(input Facts, repository string) (Facts, error) {
	facts := input
	reasons, err := sortedUnique(facts.Reasons)
	if err != nil {
		return Facts{}, fmt.Errorf("facts.reasons: %w", err)
	}
	facts.Reasons = reasons

	if len(facts.Recipients) > protocol.MaxNotificationRecipients {
		return Facts{}, fmt.Errorf("facts.recipients exceed %d", protocol.MaxNotificationRecipients)
	}
	recipients := append([]RecipientFacts(nil), facts.Recipients...)
	sort.SliceStable(recipients, func(i, j int) bool { return recipients[i].Principal < recipients[j].Principal })
	for index := range recipients {
		recipient := recipients[index]
		if !lowerHexDigest(recipient.Principal) {
			return Facts{}, fmt.Errorf("facts.recipients contains a principal that is not a lowercase public key")
		}
		if index > 0 && recipients[index-1].Principal == recipient.Principal {
			return Facts{}, fmt.Errorf("facts.recipients repeats principal %s", recipient.Principal)
		}
		if !lowerHexDigest(recipient.VisibilityRevision) {
			return Facts{}, fmt.Errorf("recipient %s: visibility_revision must be a lowercase digest", recipient.Principal)
		}
		if recipient.Preferences != nil {
			preferences, err := protocol.CanonicalNotificationPreferencesV1(*recipient.Preferences)
			if err != nil {
				return Facts{}, fmt.Errorf("recipient %s preferences: %w", recipient.Principal, err)
			}
			if preferences.Owner != recipient.Principal {
				return Facts{}, fmt.Errorf("recipient %s carries preferences owned by %s", recipient.Principal, preferences.Owner)
			}
			if preferences.Repository != repository {
				return Facts{}, fmt.Errorf("recipient %s carries preferences for another repository", recipient.Principal)
			}
			if !lowerHexDigest(recipient.PreferenceEventID) {
				// A signed revision always has an event ID. Accepting one
				// without it would make "these are the rules you published" and
				// "these are the defaults" indistinguishable in a rule pin.
				return Facts{}, fmt.Errorf("recipient %s: signed preferences must name their event ID", recipient.Principal)
			}
			recipient.Preferences = &preferences
			if recipient.OpenedPreferences != nil {
				if preferences.Sealed == nil && preferences.OwnerInterests == nil {
					return Facts{}, fmt.Errorf("recipient %s carries opened preferences without sealed interests", recipient.Principal)
				}
				opened, err := protocol.CanonicalNotificationPreferencesV1(*recipient.OpenedPreferences)
				if err != nil || opened.Sealed != nil || opened.OwnerInterests != nil {
					return Facts{}, fmt.Errorf("recipient %s opened preferences are invalid", recipient.Principal)
				}
				wirePublic, openedPublic := preferences, opened
				wirePublic.Sealed, openedPublic.Sealed = nil, nil
				wirePublic.OwnerInterests, openedPublic.OwnerInterests = nil, nil
				wirePublic.Mutes, openedPublic.Mutes = nil, nil
				wirePublic.TaskSubscriptions, openedPublic.TaskSubscriptions = nil, nil
				wirePublic.ProjectFollows, openedPublic.ProjectFollows = nil, nil
				if !reflect.DeepEqual(wirePublic, openedPublic) {
					return Facts{}, fmt.Errorf("recipient %s opened preferences do not match sealed public fields", recipient.Principal)
				}
				recipient.OpenedPreferences = &opened
			}
		} else if recipient.OpenedPreferences != nil {
			return Facts{}, fmt.Errorf("recipient %s carries opened preferences with no sealed preference document", recipient.Principal)
		} else if recipient.PreferenceEventID != "" {
			return Facts{}, fmt.Errorf("recipient %s names a preference event with no preference document", recipient.Principal)
		}
		recipients[index] = recipient
	}
	if len(recipients) == 0 {
		recipients = nil
	}
	facts.Recipients = recipients

	transitions := append([]ViewTransitionFact(nil), facts.ViewTransitions...)
	sort.SliceStable(transitions, func(i, j int) bool {
		if transitions[i].Owner != transitions[j].Owner {
			return transitions[i].Owner < transitions[j].Owner
		}
		return transitions[i].ViewCoordinate < transitions[j].ViewCoordinate
	})
	for index, transition := range transitions {
		if err := validateViewTransition(transition, repository); err != nil {
			return Facts{}, err
		}
		if index > 0 && transitions[index-1].Owner == transition.Owner &&
			transitions[index-1].ViewCoordinate == transition.ViewCoordinate {
			return Facts{}, fmt.Errorf("facts.view_transitions repeats view %s for owner %s", transition.ViewCoordinate, transition.Owner)
		}
	}
	if len(transitions) == 0 {
		transitions = nil
	}
	facts.ViewTransitions = transitions
	return facts, nil
}

// validateViewTransition proves the frozen membership evidence is about the
// exact view revision the subscription pinned.
//
// This is where a whole class of wrong notification is refused: a delta computed
// against a view somebody edited answers a different question, and its entering
// tasks would be blamed on whoever happened to touch them next.
func validateViewTransition(transition ViewTransitionFact, repository string) error {
	if !lowerHexDigest(transition.Owner) {
		return fmt.Errorf("view transition owner must be a lowercase public key")
	}
	if !lowerHexDigest(transition.IntentEventID) {
		return fmt.Errorf("view transition intent_event_id must be a lowercase event ID")
	}
	if !lowerHexDigest(transition.ViewEventID) {
		return fmt.Errorf("view transition view_event_id must be a lowercase event ID")
	}
	viewRepository, err := protocol.SavedViewCoordinateRepository(transition.ViewCoordinate)
	if err != nil {
		return fmt.Errorf("view transition view_coordinate: %w", err)
	}
	if viewRepository != repository {
		return fmt.Errorf("view transition %s is not anchored in repository %s", transition.ViewCoordinate, repository)
	}
	if !transition.TargetType.Valid() {
		return fmt.Errorf("view transition target_type %q is unknown", transition.TargetType)
	}
	if transition.TargetType == protocol.ViewTargetSlackChannel {
		if !protocol.OpaqueReference(transition.ChannelRef, protocol.MaxViewChannelRefBytes) {
			return fmt.Errorf("view transition channel_ref must be an opaque lowercase reference")
		}
	} else if transition.ChannelRef != "" {
		return fmt.Errorf("a principal view subscription forbids a channel_ref")
	}

	delta := transition.Delta
	if delta.Schema != savedview.SchemaMembershipDeltaV1 {
		return fmt.Errorf("view transition delta schema must be %s", savedview.SchemaMembershipDeltaV1)
	}
	if delta.Repository != repository {
		return fmt.Errorf("view transition delta is for another repository")
	}
	if delta.ViewCoordinate != transition.ViewCoordinate {
		return fmt.Errorf("view transition delta names another view")
	}
	if delta.ViewEventID != transition.ViewEventID {
		return fmt.Errorf("view transition delta was computed against another view revision")
	}
	if !lowerHexDigest(delta.Digest) {
		return fmt.Errorf("view transition delta digest must be a lowercase digest")
	}
	for name, ids := range map[string][]string{"entered": delta.Entered, "left": delta.Left} {
		sorted, err := sortedUnique(ids)
		if err != nil {
			return fmt.Errorf("view transition delta %s: %w", name, err)
		}
		if len(sorted) != len(ids) {
			return fmt.Errorf("view transition delta %s is not canonically ordered", name)
		}
		for position, id := range ids {
			if sorted[position] != id {
				return fmt.Errorf("view transition delta %s is not canonically ordered", name)
			}
			if !validTaskIdentifier(id) {
				return fmt.Errorf("view transition delta %s contains a non-canonical task identifier", name)
			}
		}
	}
	return nil
}

func digestJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode canonical value: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func sortedUnique(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	for index, value := range out {
		if value == "" {
			return nil, fmt.Errorf("collection contains an empty value")
		}
		if index > 0 && out[index-1] == value {
			return nil, fmt.Errorf("collection repeats %q", value)
		}
	}
	return out, nil
}

func lowerHexDigest(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validTaskIdentifier(value string) bool {
	if value == "" || len(value) > 256 || strings.TrimSpace(value) != value {
		return false
	}
	return !strings.ContainsAny(value, "\x00\r\n")
}
